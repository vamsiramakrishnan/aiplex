# A2A and Skills discovery and reported history

A2APlex and SkillsPlex discovery describe deployed instance gateways. Their audit POSTs record **reported history**; they do not execute a task/skill, authenticate the reported subject, or prove a policy decision. Native cloud-agent invocation remains the separate tenant-scoped agent-connection API.

| Coordinate | Meaning |
| --- | --- |
| Registered `Agent.ClientID` | OAuth client identity in the agent directory |
| `Instance.ID` / `Instance.TemplateID` | Deployment instance / catalog template |
| `Instance.Owner` | Deploying owner, not an inferred agent identity |
| Cloud connection `AgentID` | Native upstream provider selector, not an OAuth-client alias |
| Audit `caller_agent_id`, `callee_agent_id`, `agent_id`, `user_id` | Reported historical subjects |
| Audit `reported_by`, `reported_at` | Server-attributed verified collector and receipt time |

These coordinates are not interchangeable. Historical records may refer to removed instances or retired/unregistered subjects; current lifecycle state is not retroactively applied as live authorization. The server overwrites submitted reporter fields using verified request context. In development without verified identity, `reported_by` remains absent. `reported_by` is set when the record is created: a later `PATCH` status update leaves it as it was and does not record who made the update. Parent-chain integrity and record schema validation still apply.

## Reported delegation lifecycle

`POST /api/v1/a2a/delegations` allocates a unique ID if omitted. Caller, callee and task are required. Status defaults to `pending`; valid states are `pending`, `running`, `completed`, `failed`. Completion timing must agree with a nonnegative duration and follow the start. Historical timestamps are accepted; timestamps more than five minutes in the future are rejected.

`PATCH /api/v1/a2a/delegations/{id}` requires an explicit valid status. Pending/running records may progress to a terminal state. Running cannot revert to pending. Completed/failed records cannot be completed again, reversed, or overwritten with another result. In-memory updates check under the store lock; Firestore uses a read/write transaction. Duplicate creation returns 409 rather than overwriting audit history. Lists and gets return the same current state through independent snapshots.

A declared parent must already exist. Child caller identity must match the parent's callee; explicit instance/user coordinates must agree. Omitted child user/caller-instance coordinates inherit from the parent. Trace and parent span must match. Parent loops, missing parents and malformed/non-hex/all-zero W3C trace IDs are rejected. These are historical consistency checks, not authentication of the reported actors.

The CLI keeps the two apart. `aiplex a2a delegations list` (and `aiplex list delegations`) shows `REPORTED BY` in the default table, as `unknown` when the record has none; `CALLER` and `CALLEE` are the reported values, and the footer says that caller, callee and user are as reported and not verified. `aiplex a2a delegations get` labels the subjects `Reported caller`, `Reported callee` and `Reported user`, and shows `Reported by: <principal> (verified)` or `unknown (no verified reporter on the record)`. The help of `delegations record` says `--caller`, `--callee` and `--user` are as reported and not verified, and `record` prints that no agent was invoked. `-o json` and `-o yaml` print the API's records unchanged. `TestA2ADelegationsListShowsTheVerifiedReporterByDefault`, `TestA2ADelegationsGetLabelsReportedValuesAndTheVerifiedReporter` and `TestA2ADelegationRecordSaysValuesAreReportedAndNothingRan` in `cmd/aiplex-cli` cover this against a stub API.

`GET /api/v1/a2a/delegations/{id}/chain` returns every descendant flattened in parent-before-child order. `depth` is the longest root-to-leaf path, including the root. `total_duration_ms` sums recorded span durations, including nested work; it is not elapsed wall time. Bundled stores query the trace before traversing the selected subtree, excluding unrelated history. Traversal is bounded to 10,000 spans and depth 100 and rejects cycles; a missing optional trace-read capability uses a bounded history scan and reports an explicit limit error rather than silently returning a partial graph.

## Skills history and discovery

`POST /api/v1/skills/invocations` requires a skill and reported agent, allocates an ID when omitted, and validates `success`/`failed`, timing and trace fields. Duplicate IDs return 409. A reported `missing scope:` failure produces a dashboard denial with reason `reported_scope_missing`, distinguishable from the actual authorization path's decision.

A request without a status is recorded as `unknown` (`RecordInvocation`, `internal/api/skills.go`), so a stored `success` is what the reporter said. `aiplex skills record-invocation` takes `--status success|failed` and `--error`. It refuses any other status before making a request (exit 2). Without `--status` it sends no status, and says on stderr that the API records the invocation as `unknown`. Its output says that a reported invocation was recorded, with its ID and status, and that recording does not run the skill or prove that it ran; `-o json` prints the stored record unchanged. Neither the CLI nor the API checks that the skill, agent or instance exists, or that the reported outcome happened.

Both audit list endpoints accept `limit=1..1000`; filtering occurs before the limit. Firestore queries use the PascalCase fields actually persisted by the Go SDK's typed model writes, preserving the existing schema. The associated composite indexes are in `deploy/terraform/firestore.tf`.

Agent cards and skill manifests are served only for running instances. Discovered concrete task/skill scopes on the instance are authoritative; matching template entries supply descriptive metadata. Removed template capabilities are not re-advertised, and newly discovered skills appear even without template metadata. A nil scope list uses the legacy template fallback; an explicitly empty list does not. Discovery summaries and detail manifests use the same capability selection.

Agent-card authentication is supplied explicitly by the host through `WithAgentCardAuthSchemes`. Configuration is frozen when the option is created. Absent configuration means unspecified; it does not mean anonymous. The handler does not fabricate an issuer or infer working SPIFFE authentication from stored labels.

The mounted chi HTTP tests cover completion/list consistency, historical subjects vs verified collector, duplicate/final-state rejection, nested context, cycles, discovery drift and configured authentication. Store race tests cover concurrent completion and snapshot isolation. A local gRPC fixture exercises actual Firestore SDK document encoding and query filters/order/limits without cloud access.

## Managed shared skills, shared agents, and earned trust

Alongside deployed-instance discovery, reported history, and the unified [Marketplace catalog and authoritative analytics](marketplace.md), SkillsPlex and A2APlex provide tenant-scoped, content-addressed sharing and telemetry-earned trust on the managed path:

- **Shared skills (`/api/v1/skills`, `/ap/{id}/skills`, and SEP-2640 `/ap/{id}/mcp`)**: immutable, canonical SHA-256 content-addressed `SKILL.md` bundles (`aiplex skills create`, `publish`, `pull`, `share`, `fork`, `trust`, `attest`, `quarantine`). Pulling a bundle through `/ap/{id}/skills/{skill}/bundle` (or `/api/v1/skills/{skill}/versions/{version}`) verifies caller sharing grants (`private`, `shared`, `tenant`), enforces the access point's `min_skill_trust_tier`, `skill_rules`, and `AccessPolicy`, and writes a `source=managed`, `plane=skillsplex`, `operation=skills/bundle` ledger record carrying `resource_digest`. `aiplex skills pull` recomputes the canonical SHA-256 digest locally before writing any file to disk. On aggregate `/ap/{id}/mcp`, `initialize` advertises `resources: {}` and `extensions["io.modelcontextprotocol/skills"] = {"directoryRead": true}` when `skillsplex` is enabled, exposing `skills/list` (atomic cursor pagination), `skills/get` (including unlisted granted skills), `resources/read` (`skill://<slug>/<path>`), and `resources/directory/read` (`inode/directory` direct children). Manifests normalize `SKILL.md` YAML frontmatter (`name` + non-empty `description`) when missing and emit byte-exact `sha256:` digests and sizes matching `resources/read` verbatim. Authz, quarantine, `min_skill_trust_tier`, `skill_rules`, `AccessPolicy`, and `ap.qos` fail closed (`-32001` / `-32603`) before probing file or directory existence (zero oracle), enforce QuotaPlex on `resources/read` (`-32003` on exhaustion), and log authoritative `source=managed`, `plane=skillsplex`, `operation=skills/mcp_read` ledger records (`resources/list` remains `-32601` on aggregate MCP and `/mcp/{connection}` routes remain connection-scoped).
- **Non-invasive harness OTel skill observability**: AIPlex also ingests native harness OTLP logs (`claude_code.skill_activated`, `plugin_installed`, `plugin_loaded`, `Skill`-only `tool_result`, optional `skill.name` on `api_request`, `gemini_cli.tool_call` skill loaders, `gen_ai.skill.*`, `codex.skill_invocation`) and allowlisted Delta-only `codex.skill.injected` metrics (`/otlp/v1/metrics`) into `plane=skillsplex`, `source=reported` ledger records without altering harness behavior or adding hot-path latency.
- **Shared agents (`/api/v1/a2a/shared`, `/ap/{id}/agents`)**: immutable, secret-free declarative or delegating agent versions (`aiplex a2a shared create`, `publish`, `share`, `fork`, `invoke`, `trust`, `attest`, `quarantine`) that pin `skill_refs` by version, digest, and minimum trust tier. Saved `agent-connection` resources also support companion sharing policies (`aiplex a2a connections share` and `trust`) without embedding ACLs inside provider connection specs. Invoking a shared agent resolves each pinned skill under the caller's own identity, injects verified `SKILL.md` instructions, dispatches through the access point's model surface or delegated connection, and correlates child `skillsplex` and `llmplex` ledger records to the parent `a2aplex` exchange via `parent_request_id`.
- **What a shared-agent version runs, and what it only declares**: at run time the API reads the version's model or `delegate_connection_id`, and its pinned `skill_refs`. A version can also specify digest-pinned `delegation.children` as described below. A version with `delegate_connection_id` (`--delegate` on `aiplex a2a shared create` and `publish`) sends one managed invocation to that saved agent connection instead of calling a model; the invoking caller must be allowed to invoke the connection, and the publisher must be allowed to when the version is published. That invocation records no delegation history. `tool_refs` (`--tool-ref`) and `subagent_refs` (`--subagent-ref`) are descriptive: they are checked for shape (subagent references also for self-reference, cycles and depth among the stored shared agents) and stored with the version, but nothing calls those tools or spawns those agents at run time, so no grant, budget or trust check applies to them. The CLI help says so, and `aiplex a2a shared get` shows them as declared, not executed (`TestA2ASharedAgentFlagsSayWhatRunsAndWhatIsOnlyDeclared`).
- **Reported history does not earn trust**: records that a harness or agent sent about its own work (`POST /api/v1/a2a/delegations`, `POST /api/v1/skills/invocations`, OTLP `source=reported` logs and metrics, even when trace-corroborated against a managed `PlaneLLM` exchange) appear only in advisory counters (`reported_uses_advisory`, `activations`). Unknown ratios on zero attempts are omitted (`unknown` in the CLI), never zero.

### How trust is earned and lost

AIPlex computes trust for one version, by its `resource_digest`, from the managed records of
its calls that the [usage ledger](usage-ledger.md) still holds (90 days by default).

| A call counts as | Records |
| --- | --- |
| answered | Status `ok` |
| failed | Status `error` with a class that names a failure of the agent or skill itself: `upstream_error`, `timeout`, `model_invocation_failed`, `delegate_invocation_failed`, `child_invocation_failed` |
| neither | All others. A refusal by a policy, share, scope, approval or quota, a mistake of the caller and a fault of AIPlex say nothing about the version. They appear in `total_managed_uses` and `denied` only |

The calls of others earn the tier, not those of the owner and the creator. Of each caller the
first five calls of a day (UTC) count. Calls of an agent connection on the A2A route,
`/ap/{id}/a2a/{agent}`, neither earn nor cost trust, because their records name no
`resource_digest`. A connection that is called only there stays `unverified`.

| Tier | Needs |
| --- | --- |
| `unverified` | nothing |
| `emerging` | 5 calls of at least 2 callers, and a lower bound of the success rate (Wilson, 95%) of 0.50 |
| `trusted` | 20 calls of at least 5 callers, and a lower bound of 0.75 |
| `verified` | the attestation of an operator |
| `quarantined` | a quarantine, which overrides the others |

The failures of the one caller who had the most are left out, from the number of calls too,
and a caller counts once a call of theirs was answered. So nobody alone can keep a version
from its tier, or lift it to one, by calls that fail. A tier once earned stays while the
ledger holds the calls that earned it. Failures do not end it: where a share or an access
point asks for a tier, no call could then show that an outage is over. They appear in
`errors`, `consecutive_errors` and `success_rate`. That rate includes the calls of every
caller, so one of them can lower it. `wilson_lower_bound` and `trust_score` leave the one
caller out too.

A quarantined version refuses every call with `403 TRUST_POLICY_DENIED`, or the error `-32001`
over MCP, until an operator clears it. The A2A route does not name the quarantine: there an
agent connection answers `403 SHARE_ACCESS_DENIED` and a shared agent `404 AGENT_NOT_FOUND`.
Two things quarantine a version:

- An operator does.
- Three people judge calls of it [negatively](usage-ledger.md#feedback). The last judgement
  of each person counts, if it is later than the last quarantine or clear of the version or
  of all versions.

Errors do not, however many come in a row: calls go on to a failing agent, get its own error,
and work again as soon as it does. A quarantine that release 2.2.0 stored for errors in a row
or for refused callers does not hold.

| Kind | See the tier and the reason | Quarantine, or clear with `--clear` |
| --- | --- | --- |
| Shared agent | `aiplex a2a shared trust <id>` | `aiplex a2a shared quarantine <id>` |
| Skill | `aiplex skills trust <id>` | `aiplex skills quarantine <id>` |
| Agent connection | `aiplex a2a connections trust <id>` | `aiplex a2a connections quarantine <id>` |

The commands mean the latest version of an agent or a skill. Name another with `--version`,
or all with `--all-versions`, and clear with the same choice. The commands call `POST` and
`DELETE` on `/api/v1/a2a/shared/{id}/quarantine`, `/api/v1/skills/{id}/quarantine` and
`/api/v1/a2a/connections/{id}/quarantine`, for the roles `admin` and `deployer`.

Another operator or judgements can change a quarantine after a clear has read it and before
the clear ends it. The newer decision holds then, and the clear fails with
`409 QUARANTINE_CHANGED` and the new reason. A clear of all versions can have opened others by
then.

An agent connection has no versions. When its settings change, a quarantine by an operator
holds, and one from judgements ends. A connection and a shared agent with the same ID share
the quarantine of all versions: whoever sets or clears it for one of them does so for both.

### Invoke pinned child agents

A shared-agent version can publish a managed delegation. Create each child first and
copy its canonical digest from `aiplex a2a shared get <id> -o json`. Save a parent
manifest in this form, replacing both digest placeholders with the returned values.

```yaml
id: review
visibility: tenant
spec:
  name: Review
  delegation:
    max_cost_usd: "1.00"
    children:
      - agent_id: reviewer
        digest: "<reviewer canonical digest>"
      - agent_id: verifier
        digest: "<verifier canonical digest>"
```

```sh
aiplex a2a shared create -f review.yaml
aiplex a2a shared invoke review --access-point team --input 'Review this change.' -o json
```

AIPlex invokes the children in declaration order with the same text input. Every
edge pins one immutable target. Each child resolves its own instructions, skills,
model or further delegated children. A parent accepts one to four distinct children.
A root admits at most sixteen child exchanges and four delegation edges per path.
The whole tree shares the request cancellation signal and a five-minute deadline.
Published `subagent_refs` and `tool_refs` continue to describe relationships.

Invoke through an admitted access point. The publisher must have invoke access to
each child. At execution the original verified principal and actor need access to
the parent, each child and each leaf target. Every provider dispatch checks the
pinned ancestors' sharing, revision, trust and access-point policy again, together
with tenant lifecycle and current execution authority. The shared-agent owner also
needs access to the pinned child. An in-process grant binds these checks to the
managed child. It issues no portable credential to a remote agent.

A decimal `max_cost_usd` adds a QuotaPlex ceiling for **one invocation of that
subtree**. All managed model attempts draw from every enclosing ceiling together
with their ordinary quota and tenant budgets. The transaction includes outstanding
holds. A missing USD meter, an unpriced operation or a scale incapable of representing
the limit refuses the attempt. A protected subtree refuses opaque native-agent
connections. AIPlex has no evidence of the charges those agents can incur internally.
The ceiling covers provider exposure under the configured meter, price and upper
bound. Tariffs need deployment qualification. The in-process wrappers are local
orchestration, and each records its own request accounting. A root with a ceiling
requires QuotaPlex. A new root invocation receives a fresh subtree allowance.

A developer's existing model budget also counts eligible model calls made by
their delegated children, even when someone else published the agent. Direct
calls and descendant calls share that developer allowance across root
invocations. Either the existing budget or the subtree ceiling can stop the
next child before model dispatch. Request budgets also count eligible local agent
invocations. Reproduce this with the [delegated spend example](../examples/budgets/README.md#share-one-developer-budget-with-delegated-agents).

The success response contains `children` with immutable agent pins and child
request IDs, followed in the output text by each child's answer in order. The
root and its managed descendants share a server-issued `delegation_run_id`.
Ledger rows also carry `root_request_id` and the immediate `parent_request_id`.
The request ID correlates records and can originate at ingress. Only the verified
context carries authority and the budget. Caller-supplied lineage cannot select
an allowance.

The first failed child stops later siblings. Completed siblings keep their effects.
The error gives the root request ID and `details.completed_children` for verified
immediate successes. If a managed model exhausts an existing budget, the error
preserves the budget explanation QuotaPlex authorizes for the caller. If a child's
provider gave no complete answer, the error keeps the child's
[code, message and `X-Should-Retry`](access-points.md#response-headers), which say
whether a repeat can run twice. The header is always `false` once a sibling has
completed, because a repeat runs that sibling again. A failed child's provider may
already have executed. Read the root receipt with
`aiplex quota attempt <attempt-id>` when present, and use
`aiplex usage records --parent-request-id <id>` to follow recorded children. A
missing row leaves the outcome unknown. The runtime never replays earlier siblings
to recover a partial run. A fresh invocation can repeat their work. There is no
durable workflow resumption or remote worker cancellation in this synchronous API.

---

## What an agent spends inside

A shared agent makes its model calls as the caller who invoked it. The calls use that caller's access point, policy and budget, not the agent owner's.

- One invocation writes one parent record for the agent. Each model call, delegate call and child call the agent makes writes its own record. Each child has `parent_request_id` set to the parent's request ID.
- To list the children of a call, run `aiplex usage records --parent-request-id <id>`.
- A child keeps the caller's tenant, principal, actor, caller kind and access point. It has its own request ID.
- The caller's `X-Aiplex-Funding-Account` header is passed to the child. The quota plan reads it as the funding account. A name that conflicts with the funding account configured on the operation's quota binding is refused with `QUOTA_FUNDING_DENIED`. A name that is not an eligible funding account for the caller is refused with `QUOTA_FUNDING_UNAVAILABLE`. In both cases the model is not called.
- A usage record has no payer field. It does not show the funding account either. The record's `quota_attempt_id` names the quota attempt that chose the account.
- Skills are records of their own. A shared agent's `tool_refs` only describe tools. The agent runs no tools.

Native and external agents write one record per exchange. Token usage is always unknown. Cost is unknown unless a quota or an operator price applies to the exchange itself. The inner model and tool calls of such an agent are not seen by AIPlex. They are not limited by AIPlex and are not in any total. A per-request price covers only the exchange. A delegation `max_cost_usd` refuses opaque agents (see [managed shared skills, shared agents, and earned trust](#managed-shared-skills-shared-agents-and-earned-trust)).

Calls that a native agent makes back through an AIPlex access point with its own credential are recorded as that credential's calls. They are not linked to the parent exchange.

---

## Open A2A protocol gateway (`/.well-known/agent.json` and `/a2a/{agent}`)

In addition to AIPlex's proprietary `/ap/{id}/agents/{agent}/invoke` route, each access point exposes the open Agent-to-Agent (A2A) protocol discovery and JSON-RPC 2.0 gateway (`pkg/a2aprotocol`, `internal/api/a2a_protocol.go`):

- **Caller-filtered, secret-free Agent Card (`GET /ap/{id}/.well-known/agent.json`)**: builds an `AgentCard` combining visible `SharedAgent` definitions and admitted `agents[]` connections on the access point that the verified caller is authorized to see. `url` points to `<PublicURL>/ap/{id}/a2a`; upstream endpoints, `identity_ref`, `secret_ref`, and auth material never appear in the card. Upstream card parsing (`ParseAgentCard`) caps cards at `256 KiB` and `64` skills, rejects duplicate/escaped JSON keys and unknown fields, and allows only canonical HTTPS URLs (or loopback HTTP in dev mode) without userinfo, query strings, fragments, or metadata IPs.
- **Strict JSON-RPC 2.0 execution (`POST /ap/{id}/a2a/{agent}`)**: accepts single JSON-RPC 2.0 objects only (batches, duplicate/escaped keys, invalid `params.id` or a second spelling of it such as `ID`, depth above `64`, or payloads above `8 MiB` fail with `400`). Supported methods:
  - `tasks/send`
  - `tasks/sendSubscribe` (finite SSE stream validated via `ValidateTaskStreamContext`: `DefaultMaxStreamBytes = 8 MiB`, `DefaultMaxStreamEvents = 4096`, `DefaultMaxStreamDuration = 5m`; enforces matching JSON-RPC `id` and a terminal status/error — `completed`, `failed`, `canceled`, `rejected`, or `final: true` — with zero events after termination)
  - `tasks/get`
  - `tasks/cancel`
- **External `ProviderA2A` (`"a2a"`) and `SharedAgent` dispatch**: `agent-connection` resources support `provider: "a2a"` alongside cloud-hosted providers, using canonical HTTPS endpoints (or loopback in dev mode) and validating operations `send`, `send-subscribe`, `get`, `cancel`, and `card`. `SharedAgent` targets execute with the same gateway governance and attribution.
- **A task belongs to the caller who started it**: whoever first sends a task ID to an agent owns that task, on every route to the agent: `/ap/{id}/a2a/{agent}`, `/ap/{id}/agents/{agent}/invoke`, `/api/v1/a2a/connections/{id}/invoke`, and a shared agent that delegates to the connection. The owner is the principal together with the agent that acts for it, if there is one. A call of anybody else for the task is refused with `403 TASK_FORBIDDEN`, before a credential is requested and before the agent sees anything. `tasks/get` and `tasks/cancel` return `404 TASK_NOT_FOUND` for a task of which AIPlex does not know who started it. Whoever sends to such a task next owns it, so the caller who started it can send to it once more. A caller becomes the owner when the call goes to the agent. One that is refused before, or for which there is no credential, takes no task. A shared agent on the A2A route has to answer first. If two callers send a new ID at the same moment, the later one is refused when its call would go out, or after the shared agent has run. The replicas share the owners (resource kind `a2a-task-owner`), and an owner does not expire, because the agent decides how long it keeps a task. Each task leaves one record of a few hundred bytes. When the owner cannot be read or stored, the call is refused with `503 TASK_STORE_UNAVAILABLE`.
- **How AIPlex tells agents apart**: by the `endpoint` of their connection, without regard to letter case and a slash at the end. The same task ID at another `endpoint` is another task. A connection whose `endpoint` changes keeps its tasks. An agent that is saved under two addresses, say an internal and a public one, counts as two agents. Another caller who knows the task ID can then use the task over the other address, so save such an agent under one.
- **Governance, telemetry, and alerts**: every A2A request passes `RequireExecutionAdmission`, `a2a:agent:{id}:{op}` scope checks, `agent-connection-acl` sharing, `min_agent_trust_tier` / `agent_rules` / quarantine checks, and compiled `AccessPolicy`. Usage writes `plane=a2aplex` records, and denials or quarantines emit content-free `policy.denial` / `trust.quarantined` alerts.

**Validation note**: Agent Card assembly/parsing, strict JSON-RPC 2.0 request/stream validation, `ProviderA2A` execution, `ResourceTaskStore` CAS isolation, and access-point A2A gateway flows are tested hermetically against mock A2A servers and loopbacks (`pkg/a2aprotocol`, `internal/api/a2a_protocol_test.go`, `internal/api/wave2a_cohesion_test.go`). Live external third-party A2A servers were not invoked in CI.

### A2A 0.3 clients

The gateway speaks A2A protocol version 0.3.0. The spec is at <https://raw.githubusercontent.com/a2aproject/A2A/v0.3.0/docs/specification.md>.

Methods accepted on `POST /ap/{id}/a2a/{agent}`:

- `message/send` sends one message and gets one answer.
- `message/stream` sends one message and gets a stream of events.
- `tasks/get` and `tasks/cancel` work on a task the caller owns.
- `tasks/send` and `tasks/sendSubscribe` keep working as before.

A2A 1.0 method names (`SendMessage`, `SendStreamingMessage`, `GetTask`, `CancelTask`, `ListTasks`, `SubscribeToTask`) are refused. On `message/send` and `message/stream`, an `A2A-Version` header or query value other than `0.3` or `0.3.<digits>` is refused with `400 A2A_VERSION_NOT_SUPPORTED`. The `tasks/*` methods do not check it. A message method without that header is accepted as 0.3.

Client libraries, from the SDK sources (not tested here):

- The Python `a2a-sdk` 1.x and `google-adk` pick the 0.3 wire from the agent card. A card with `protocolVersion: "0.3.0"` is enough.
- `@a2a-js/sdk` 1.x needs `legacyCompat` enabled to use 0.3.

The agent card for one agent is `GET /ap/{id}/a2a/{agent}/.well-known/agent-card.json`. It needs the caller's token, like every `/ap` route. It holds no endpoint, credential or identity reference. A hidden, quarantined or unknown agent gets the same `404 AGENT_NOT_FOUND`. The card is served only for an agent in the access point's listing, which holds at most 64 agents (connected agents first). An agent past that limit gets `404 AGENT_NOT_FOUND` on its card, although `POST /a2a/{agent}` still serves it.

The access-point card `GET /ap/{id}/.well-known/agent.json` is a listing of the agents. Its `url` is not a JSON-RPC endpoint. Send messages to the per-agent URL above.

Rules that apply to 0.3 messages:

- A task ID and a context ID belong to the first caller that binds them. The owner is the tenant, the principal and the actor. A call from anybody else is refused with `403 TASK_FORBIDDEN` or `403 CONTEXT_FORBIDDEN`.
- The gateway checks the IDs in the agent's answer before it sends the answer. If the answer names an ID that another caller owns, the answer is withheld with the status of that refusal (`403`, or `503` when the owner cannot be read) and the agent's text is not returned. A stream is checked the same way before any event is sent.
- IDs must match `[A-Za-z0-9._-]{1,128}`. Other IDs are refused. For example, ADK context IDs such as `ADK/app/user/session` are refused.
- The `tenant` member is refused. The tenant comes only from the verified token.
- On `message/send` and `message/stream`, these are refused: `configuration.pushNotificationConfig`, `referenceTaskIds`, and any member that the gateway does not list as allowed. Push notifications are not supported.
- `message.taskId` is accepted for a connected agent. For a shared agent it is refused, because a shared agent keeps no tasks.
- A shared agent answers `message/send` with one `Message` (`kind: "message"`, `role: "agent"`). It accepts text parts only, and each message is one fresh run. It keeps no task and no conversation. Its `contextId` is only echoed when the caller sent one, and it is owned as above.
- A stream from the agent is read to the end and validated before the first byte is sent. A stream that does not validate is refused.

Out of scope for now:

- A2A 1.0.
- `tasks/resubscribe`, and the `tasks/pushNotificationConfig/*` methods.
- Push notifications.
- The authenticated extended card (`agent/getAuthenticatedExtendedCard`).
- The gRPC and REST bindings.
- Security schemes on the card.
- Upstream card discovery at `/.well-known/agent-card.json`. Upstream discovery still uses `/.well-known/agent.json`.

Validation note: the 0.3 message path is tested hermetically against mock A2A agents. It has not been validated against a real A2A SDK or a real agent.

