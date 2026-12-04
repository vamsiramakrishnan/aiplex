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

A request without a status is recorded as `success`, whatever happened (`RecordInvocation`, `internal/api/skills.go`), so a stored `success` is either what the reporter said or this default; the record does not say which. `aiplex skills record-invocation` takes `--status success|failed` and `--error`. It refuses any other status before making a request (exit 2). Without `--status` it still sends no status, for compatibility, and says on stderr that the API records the invocation as success. Its output says that a reported invocation was recorded, with its ID and status, and that recording does not run the skill or prove that it ran; `-o json` prints the stored record unchanged. Neither the CLI nor the API checks that the skill, agent or instance exists, or that the reported outcome happened.

Both audit list endpoints accept `limit=1..1000`; filtering occurs before the limit. Firestore queries use the PascalCase fields actually persisted by the Go SDK's typed model writes, preserving the existing schema. The associated composite indexes are in `deploy/terraform/firestore.tf`.

Agent cards and skill manifests are served only for running instances. Discovered concrete task/skill scopes on the instance are authoritative; matching template entries supply descriptive metadata. Removed template capabilities are not re-advertised, and newly discovered skills appear even without template metadata. A nil scope list uses the legacy template fallback; an explicitly empty list does not. Discovery summaries and detail manifests use the same capability selection.

Agent-card authentication is supplied explicitly by the host through `WithAgentCardAuthSchemes`. Configuration is frozen when the option is created. Absent configuration means unspecified; it does not mean anonymous. The handler does not fabricate an issuer or infer working SPIFFE authentication from stored labels.

The mounted chi HTTP tests cover completion/list consistency, historical subjects vs verified collector, duplicate/final-state rejection, nested context, cycles, discovery drift and configured authentication. Store race tests cover concurrent completion and snapshot isolation. A local gRPC fixture exercises actual Firestore SDK document encoding and query filters/order/limits without cloud access.

## Managed shared skills, shared agents, and earned trust

Alongside deployed-instance discovery and reported history, SkillsPlex and A2APlex provide tenant-scoped, content-addressed sharing and telemetry-earned trust on the managed path:

- **Shared skills (`/api/v1/skills`, `/ap/{id}/skills`)**: immutable, canonical SHA-256 content-addressed `SKILL.md` bundles (`aiplex skills create`, `publish`, `pull`, `share`, `fork`, `trust`, `attest`, `quarantine`). Pulling a bundle through `/ap/{id}/skills/{skill}/bundle` (or `/api/v1/skills/{skill}/versions/{version}`) verifies caller sharing grants (`private`, `shared`, `tenant`), enforces the access point's `min_skill_trust_tier` and `skill_rules`, and writes a `source=managed`, `plane=skillsplex`, `operation=skills/bundle` ledger record carrying `resource_digest`. `aiplex skills pull` recomputes the canonical SHA-256 digest locally before writing any file to disk.
- **Shared agents (`/api/v1/a2a/shared`, `/ap/{id}/agents`)**: immutable, secret-free declarative or delegating agent versions (`aiplex a2a shared create`, `publish`, `share`, `fork`, `invoke`, `trust`, `attest`, `quarantine`) that pin `skill_refs` by version, digest, and minimum trust tier. Saved `agent-connection` resources also support companion sharing policies (`aiplex a2a connections share` and `trust`) without embedding ACLs inside provider connection specs. Invoking a shared agent resolves each pinned skill under the caller's own identity, injects verified `SKILL.md` instructions, dispatches through the access point's model surface or delegated connection, and correlates child `skillsplex` and `llmplex` ledger records to the parent `a2aplex` exchange via `parent_request_id`.
- **What a shared-agent version runs, and what it only declares**: at run time the API reads the version's model or `delegate_connection_id`, and its pinned `skill_refs`. A version can also specify digest-pinned `delegation.children` as described below. A version with `delegate_connection_id` (`--delegate` on `aiplex a2a shared create` and `publish`) sends one managed invocation to that saved agent connection instead of calling a model; the invoking caller must be allowed to invoke the connection, and the publisher must be allowed to when the version is published. That invocation records no delegation history. `tool_refs` (`--tool-ref`) and `subagent_refs` (`--subagent-ref`) are descriptive: they are checked for shape (subagent references also for self-reference, cycles and depth among the stored shared agents) and stored with the version, but nothing calls those tools or spawns those agents at run time, so no grant, budget or trust check applies to them. The CLI help says so, and `aiplex a2a shared get` shows them as declared, not executed (`TestA2ASharedAgentFlagsSayWhatRunsAndWhatIsOnlyDeclared`).
- **Earned trust vs reported history**: earned trust tiers (`quarantined` < `unverified` < `emerging` < `trusted` < `verified`) are computed strictly per canonical `resource_digest` from `source=managed` ledger records (Sybil-capped per principal per UTC day, requiring non-owner peer breadth and Wilson 95% confidence lower bounds, plus admin attestation for `verified` and automatic/operator quarantine). Reported records (`POST /api/v1/a2a/delegations`, `POST /api/v1/skills/invocations`, OTLP `source=reported` logs) appear only in advisory counters (`reported_uses_advisory`) and **never** promote earned trust tiers. Unknown ratios on zero attempts are omitted (`unknown` in the CLI), never zero.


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

The success response contains `children` with immutable agent pins and child
request IDs, followed in the output text by each child's answer in order. The
root and its managed descendants share a server-issued `delegation_run_id`.
Ledger rows also carry `root_request_id` and the immediate `parent_request_id`.
The request ID correlates records and can originate at ingress. Only the verified
context carries authority and the budget. Caller-supplied lineage cannot select
an allowance.

The first failed child stops later siblings. Completed siblings keep their effects.
The error gives the root request ID and `details.completed_children` for verified
immediate successes. A failed child's provider may already have executed. Read
the root receipt with `aiplex quota attempt <attempt-id>` when present, and use
`aiplex usage records --parent-request-id <id>` to follow recorded children. A
missing row leaves the outcome unknown. The runtime never replays earlier siblings
to recover a partial run. A fresh invocation can repeat their work. There is no
durable workflow resumption or remote worker cancellation in this synchronous API.

