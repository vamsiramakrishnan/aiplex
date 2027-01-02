# Naming and glossary

## What "plex" means

AIPlex groups its capabilities into modules. Start with the thing you want to use. The CLI and API use the names in the last two columns.

| Work with | Module | What you can do | CLI | Managed API |
| --- | --- | --- | --- | --- |
| Agents | **A2APlex** | Invoke a registered cloud agent, publish and share versioned reusable agents with pinned skills and earned trust tiers, or delegate work over the Agent2Agent protocol (A2A). | `aiplex a2a` | `/api/v1/a2a` |
| Models | **LLMPlex** | Offer model endpoints across providers and forward requests in the provider's native protocol. | `aiplex llm` | `/api/v1/llm` |
| Tools | **MCPlex** | Expose selected tools from MCP servers at one access point and control who can call them. | `aiplex mcp`, `aiplex tools`, `aiplex tool-auth` | `/api/v1/mcp` |
| Harnesses and other clients | **ClientPlex** | Choose a profile, register a client and review its configuration. Use `connect` to point an installed harness at an access point. | `aiplex clients`, `aiplex connect` | `/api/v1/clients` |
| Identity and login | **IdentityPlex** | Verify human and agent identities, look up authoritative directory groups, serve `/.well-known/aiplex-auth` login discovery, broker per-user `delegated-oauth` sessions, and connect native cloud agent governance. | `aiplex identity`, `aiplex login` | `/.well-known/aiplex-auth`, `/api/v1/identity`, `/api/v1/iam/native` |
| Skills | **SkillsPlex** | Publish, share, fork, pull and govern content-addressed skill bundles with earned trust tiers, plus list deployed skill servers and invocation history. | `aiplex skills` | `/api/v1/skills` |
| Budgets and limits | **QuotaPlex** | Admit a supported managed call against its limits and settle it from usage evidence. | `aiplex budgets`, `aiplex quota` | `/api/v1/budgets`, `/api/v1/quota` |

The [endpoint broker](endpoint-broker.md) runs on a managed Linux workstation. It checks the calling process and forwards one request. IdentityPlex verifies caller identity and QuotaPlex enforces the budget separately.

Run `aiplex modules list` to check which modules your API enables, and
`aiplex modules capabilities` for current operational availability. A **module**
is an independently registered capability with a lifecycle and published
contract. A **plane** classifies a workload or managed exchange: `llmplex`,
`mcplex`, `a2aplex`, or `skillsplex`. ClientPlex, QuotaPlex and IdentityPlex (`identity`)
are modules without being workload planes. Identity, access points and the usage
ledger are shared across modules.

## Glossary

**[SandboxPlex](sandboxplex.md)** manages sandbox capacity through `aiplex sandboxes` and `/api/v1/sandboxes`. A lease holds capacity for one attempt. The scheduler starts the sandbox and reports the outcome. AIPlex tracks the lease separately from model usage.

### Entry points

| Term | Meaning |
| --- | --- |
| **Access point** | A named, stable URL (`/ap/{id}/...`) in front of a chosen set of models, tools and skills for a chosen audience. It admits callers by kind and identity before any model or tool work happens. Specified in [access points](access-points.md). |
| **Access policy** | A saved tenant resource (`kind: access-policy`, managed with `aiplex policies`) evaluated across `tenant`, `access_point`, and `model_surface` / `tool_connection` scopes on all four workload planes (`model`, `tool`, `skill`, `agent`). Scopes narrow monotonically, unknown group membership fails closed, and rules filter discovery and project static client allowlists. See [access policies](access-policies.md). |
| **Managed path** | A request served by the AIPlex API: access points (`/ap/{id}/...`) and the managed endpoints under `/api/v1/...`. The caller is verified, admitted, optionally checked against quota, and the call is written to the usage ledger. |
| **Gateway path** | A request routed by Envoy AI Gateway (`/llm/*`, `/mcp/*`, `/a2a/*`) and authorized by `aiplex-authz`. It is a separate path: the managed path does not admit or meter it. In these docs "the gateway" means Envoy unless a sentence says otherwise. |
| **Managed exchange** | One request and its response on the managed path. It is the unit the usage ledger records. |
| **[MCP task](mcp-task.md)** | A bounded, read-only program that the API runs in two phases. The first reads tools to produce a value. The second makes a fresh read and checks that value. A task budget protects part of the total for verification. Each call also draws against the caller's ordinary limits. |

### Who is calling

| Term | Meaning |
| --- | --- |
| **Caller** | Whoever presents a credential. Every caller is exactly one kind: agent, client or user. The kind comes from the verified token and cannot be set by the request. See [callers](https://vamsiramakrishnan.github.io/aiplex/docs/concepts/callers). |
| **Agent** | A registered workload, or an agent acting for a user. |
| **User** | A person who signed in through an identity provider. |
| **Client** | In access-point policy, a caller with a verified authorized party (`azp`) matching a ClientPlex registration. A workload or delegated actor keeps the `agent` kind and can also carry client attribution. |
| **Harness** | The program that runs a coding agent’s work session. Claude Code, Codex and Gemini CLI are harnesses. A harness can use a developer’s token to call models and tools. Choosing `--client codex` selects configuration for Codex. The token determines the caller kind. |
| **Principal** | The verified subject on whose authority a request acts. It may be a person, workload or client. `principal_id` is the canonical issuer/pool/subject identity; it is not an email address or a raw provider subject. In a delegated call it identifies the subject on whose behalf the actor acts. |
| **Actor** | The verified delegated agent doing the calling (the token's `act` claim). `actor_id` is its canonical identity. Usage and audit records keep principal and actor separately. An actor never inherits an operator role merely by acting for an operator. |
| **OAuth client ID** | The identity-provider client identifier, including the legacy Agent resource's `client_id`. It belongs to the authentication namespace. |
| **Session record** | What all replicas share about one user's delegated OAuth session: the secret version that holds it, its refresh claim, or the reason why it ended. It holds no token. See [session record](identityplex.md#session-record). |
| **Refresh claim** | The right of one replica to exchange the refresh token of a session, for at most a minute at a time. The session record holds its random name and its end. See [one refresh at a time](identityplex.md#one-refresh-at-a-time). |
| **Client registration ID** | A ClientPlex configuration registration. Verified `azp` may link a caller to it; a string that merely looks like the ID does not establish that link. It is distinct from a client profile ID such as `codex`. |

### Tenants, groups and funding

These coordinates stay separate ([enterprise enforcement](enterprise-enforcement.md)): a group does not select a tenant, and a budget does not pay.

| Term | Meaning |
| --- | --- |
| **Tenant** | The trusted boundary a request belongs to. Saved resources, quota and usage records are keyed by it; some older administration records, such as OAuth agent registrations, are deployment-wide. Connected execution, run history and administration share the verified-identity policy: exactly one effective `aiplex:tenant:<id>` grant, otherwise a verified workforce domain mapped by the operator's `AIPLEX_DOMAIN_TENANT_MAP`, otherwise the configured home tenant. Invalid or ambiguous explicit grants are refused without fallback. A header, query or body field never selects a tenant. See [tenant authority](tenant-authority.md). |
| **Home tenant** | The deployment's own tenant, `AIPLEX_TENANT_ID` (`development` under `aiplex dev`). It is the fallback for a verified caller with neither an explicit tenant grant nor an applicable operator-pinned workforce domain mapping; with no home tenant outside development mode, such a request is refused. Anonymous callers require the explicit development path. Live user identity providers and agent identity bindings authenticate only from the configured home tenant. |
| **Identity pool** | The namespace an identity source verifies subjects into. `principal_id` is a digest of issuer, pool and subject, so one subject in two pools is two principals. A configured identity source has its own workforce or workload pool; a tenant's user identity providers use `user-federation/<tenant>` (shown as `principal_pool`) and its agent identity bindings use `agent-federation/<tenant>`. A pool is not a tenant, and a tenant can have several pools. |
| **Group** | A membership written `{source, id}`. `id` is the group's ID at its identity provider or directory. `source` names who verified it: for a token's group claim or a provider directory it is derived from the verifying issuer and identity pool (`source-…`); for a QuotaPlex membership authority it is one of the authority's configured sources, and that authority feeds quota decisions, not access-point or role-binding checks. Access points and budgets match both parts, so one name from two sources is two groups; role bindings name the issuer and pool separately. A display name, email domain or caller-supplied cost-center label is never a group. A missing or overage group claim is unknown membership, not an empty list, and a principal's groups are not its delegated actor's. |
| **Funding account** | An entry in the `accounts` list of the operator's QuotaPlex policy: an ID, a priority, and the principals, actors or groups eligible to spend from it (or the whole tenant). It is a policy coordinate, not an identity, group, tenant or saved budget, and need not match any of them one to one. A person's groups do not make an agent eligible, or the reverse. |
| **Payer** | The one funding account selected for an attempt (`payer_id` in its quota plan and decision): the eligible account named by `X-Aiplex-Funding-Account`, otherwise the eligible account with the highest priority. Equal priorities without a selection are refused, as is a named account the caller is not eligible for: the header chooses among eligible accounts and never grants eligibility. A sponsor or delegated user is not automatically the payer, and the payer is not switched after dispatch. |
| **Budget** | Unqualified, a saved tenant resource (`kind: budget`, managed with `aiplex budgets`; also called a tenant budget or saved budget) that caps cost, tokens or requests for its members over one to eight windows, in a tree of at most four levels (up to 128 budgets per tenant). A request draws from every matching budget and its parents in the same QuotaPlex admission as the operator policy. A budget limits spending; it does not select or replace the payer. See [budgets](budgets.md). |
| **Counter scope (`counter_scope`)** | On partitioned `override_group` budgets, selects whether QuotaPlex isolates counters per budget (`budget`, default) or shares one `override-group:<group>` counter across tier switches (`override_group`). |
| **Budget adjustment** | A saved per-principal or per-actor resource (`kind: budget-adjustment`, O(1) SHA-256 ID `<target_kind>:<target_id>/<sha256(scope_key)>`) holding up to 64 `override_limit` overrides and expiring `top_up` grants on a partitioned budget or `override_group`. |
| **Policy budget** | A `budgets` rule in the operator's QuotaPlex policy, scoped to a tenant, account, principal, actor, group, resource or capacity pool. It is deployed with the policy, not saved as a resource. Policy budgets and saved budgets both keep counters in QuotaPlex: `aiplex quota balance <key>` reads one counter by the key `aiplex quota inventory budgets` lists, never by a saved budget's ID. An LLM route's `budget` field is neither: it adds warning headers to reported usage and refuses nothing. |

### What is being called

| Term | Meaning |
| --- | --- |
| **Provider** | Unqualified, a model vendor or endpoint family (OpenAI, Anthropic, Bedrock, ...). Other uses are always qualified: *identity provider*, *deployment provider*. |
| **Wire** | The request and response protocol a caller's SDK speaks, such as OpenAI Chat Completions, OpenAI legacy FIM `/v1/completions`, Anthropic Messages, Gemini `generateContent`, or `google-cloudcode-pa` (`v1internal`). AIPlex forwards in the provider's native wire unless an explicit bridge is configured. |
| **Cross-protocol bridge** | An opt-in adapter configured on an access-point model (`AccessPointModel.bridge`) or per routed backend (`backends[].bridge`): `genai-to-anthropic`, `openai-chat-to-anthropic`, `anthropic-to-openai-chat`, or `anthropic-to-genai`, translating request, unary response, and incremental SSE payloads across client and provider wire protocols with non-2xx error passthrough. |
| **Schema pin (`schema_pin`)** | An optional SHA-256 tool-definition digest policy on a `tool-connection` (`mode`: `enforce` or `audit`, `pins` map of `tool -> sha256:<hex>`) that verifies `tools/list` definitions, blocks drift with `502 TOOL_SCHEMA_DRIFT` in `enforce` mode, and emits content-free `tool.schema_drift` alerts in both modes. |
| **MCP session (`mcp-session`)** | A durable `resources.Store` session binding `MCP-Session-Id` to `(tenant_id, principal_id, actor_id, access_point_id, connection_id)` (`ResourceSessionStore`, default 30m TTL, max 4096) with `DELETE` revocation and fail-closed cross-owner rejection (`403 SESSION_FORBIDDEN`). |
| **A2A protocol gateway** | The open Agent-to-Agent protocol surface on an access point (`GET /ap/{id}/.well-known/agent.json` for a caller-filtered secret-free `AgentCard`, and `POST /ap/{id}/a2a/{agent}` for strict JSON-RPC 2.0 `tasks/send`, `tasks/sendSubscribe`, `tasks/get`, and `tasks/cancel`) backed by `ProviderA2A` (`"a2a"`) or `SharedAgent` targets and durable CAS `ResourceTaskStore` (`a2a-task-owner`) task ownership. |
| **Marketplace** | The unified, fail-closed, secret-free multi-plane catalog (`GET /api/v1/marketplace`) across `skill`, `tool`, and `agent` planes paired with operator-only authoritative vs advisory usage analytics (`GET /api/v1/marketplace/analytics`). See [marketplace](marketplace.md). |
| **Model surface** | A saved model configuration in LLMPlex: an operator-approved provider origin, a credential reference, and an allowlist of operations and models. It is the model-side counterpart of a connection. See [model surfaces](model-surfaces.md). Use this qualified name for the saved resource. |
| **Access-point surface configuration** | The nested `surfaces` settings that expose models, tools or skills on an access point. These are not separate saved model-surface resources. |
| **Client form factor** | The kind of application a client profile configures, such as `cli`, `desktop`, `acp`, or `web` (`antigravity-web`). The existing ClientPlex wire field is `surface`; it is retained for compatibility and does not identify a model surface. |
| **Join link** | The address an administrator sends to a team: the public URL, `/join`, and an access point ID. It holds no secret and grants nothing; who may call is decided by the access point and the grants. `aiplex join` takes it. |
| **Connection** | A registered upstream that is not a model: an MCP tool server (*tool connection*) or a cloud agent (*agent connection*). `aiplex connect` is unrelated; it prints client configuration. |
| **Route** | Unqualified, a model routing rule in LLMPlex. Envoy routes and API routes (as in "route policy") are always qualified. |
| **Profile** | A *client profile* defines the protocols and configuration a client supports (`claude-code`, `codex`, `gemini-cli`, `antigravity`, `antigravity-acp`, `antigravity-web`, `claude-desktop`). A *metering profile* defines which usage a gateway can measure and enforce. |
| **Export bundle** | The JSON or YAML file that `aiplex export` writes and `aiplex import` reads: the configuration of one tenant, without secret values, usage or balances. It is neither a skill bundle nor an enrollment bundle. See [moving data](storage-and-databases.md#moving-data). |
| **Deployment template** | A template from the deployment catalog that can create an instance. Console tabs say **Deployment templates**. A model catalog, a skill bundle registry and an agent exchange are separate inventories and must be qualified. |
| **Deployed agent / deployed server** | A running or previously deployed instance in A2APlex, MCPlex or SkillsPlex. This is distinct from an OAuth agent registration, cloud-agent connection or published reusable agent. |
| **OAuth agent registration** | The record `aiplex agents register` creates (`/api/v1/agents`, the legacy Agent resource): an OAuth client ID, auth method, grant types and a scope ceiling, registered with the configured authorization server when there is one. It is an identity a workload signs in as; it deploys, runs and shares nothing. New registrations record additive `tenant_id` ownership from the caller's verified tenant and are visible to that tenant (while legacy unscoped registrations remain visible to the home tenant and `client_id` stays globally unique). Workload identity bindings (`aiplex agents identity`) are separate tenant resources (`agent-identity`) that name a registration's client ID. The `agents` list of an `aiplex apply` manifest holds registrations. |
| **Shared agent** | A tenant resource (`shared-agent`) managed with `aiplex a2a shared`: immutable, content-addressed versions of an agent definition (model, instructions and skill references, each optionally pinned to a version or digest, or a hand-off to an agent connection), with an owner, visibility, grants and an earned trust tier. Invoking one runs a chosen version for the invoking caller. It holds no secret and has no OAuth client of its own. The reusable agents of the module table, and the published reusable agent above, are shared agents. |

### What is recorded and limited

| Term | Meaning |
| --- | --- |
| **Usage ledger** | The record of every managed exchange: caller, resource, counts and cost. See [the usage ledger](usage-ledger.md). |
| **Unknown** | A count, price, cost or trust ratio AIPlex could not establish. It is shown as unknown, never as zero. |
| **Estimated** | A cost computed from a price you set or imported, as opposed to one a provider reported. |
| **Reported** | A ledger record that a harness or agent sent about its own work (`source=reported`), as opposed to one AIPlex observed on the managed path (`source=managed`). A report is not proof the work was authorized and never promotes an earned trust tier. |
| **Egress callout (`egress_callout`)** | A ledger record (`usageledger.SourceEgressCallout = "egress_callout"`) produced when an enterprise forward proxy, SWP, Envoy filter, or managed browser companion evaluates (`POST /api/v1/egress/evaluate`) and settles (`POST /api/v1/egress/settle`) an outbound call through AIPlex. Treated as an authoritative source alongside `managed` in [marketplace analytics](marketplace.md). |
| **Egress bridge** | Envoy plus `aiplex-egress-extproc`, which turns Envoy external processing into egress callouts for governed provider hosts and refuses other hosts. The Helm chart runs one by default (`egress.enabled`); `aiplex envoylite render --egress` renders one elsewhere. Not a cross-protocol bridge: it never translates wires. See [enforced egress](enforced-egress.md#the-egress-bridge-in-the-helm-chart). |
| **Quota binding** | The entry of the [quota configuration](quotaplex-integration.md) that says how one operation of one resource is metered: provider, billing project, region, metering profile and, where needed, the provider's limits. With QuotaPlex on, a call without a binding is refused with `QUOTA_COVERAGE_UNAVAILABLE`. |
| **Prefix-hash routing affinity** | Opt-in routed-model configuration (`routing.affinity.mode: "prefix_hash"`, `routing.affinity.max_prefix_bytes`) that hashes a bounded request prompt prefix via HRW Rendezvous weights for prompt-cache stickiness while retaining zero prompt bytes. |
| **Alert** | An event about something that needs an operator, sent to the webhooks that subscribe to its type. It holds identifiers, amounts and states, never credentials, prompts or responses. [Alert webhooks](alerts.md) lists every type. |
| **Standing condition** | A state that lasts until someone acts and that every replica can read again, such as expired provider limit evidence. Its alert reaches each webhook once for all replicas together; the `alert-delivery` resource records what a webhook has accepted. |
| **Trust tier** | What one version of an agent or skill, by its digest, has earned through the calls of others or got from an operator: `quarantined`, `unverified`, `emerging`, `trusted` or `verified`. See [how trust is earned and lost](a2a-skills-audit.md#how-trust-is-earned-and-lost). |
| **Settlement** | Recording what a request actually used against the budget that admitted it, after the response. |
| **Provisional settlement** | A settlement without a final usage report: what the provider had reported, and an estimate for the rest. It is made only for calls that [ended by age](quotaplex-integration.md#calls-without-a-final-usage-report), when an operator has allowed it, and it is final. Such usage is marked `estimated`. |
| **Open attempt** | An attempt that still holds budget or a permit: `admitted` (not sent yet), `dispatching` (sent, no final report yet) or `unknown` (ended without a final report). See [open attempts](quotaplex-core.md#open-attempts-and-lost-replicas). |
| **Caller rate limit** | How many requests one caller may send to the API in a one-minute window, whatever they cost. It protects replicas from a flood and is separate from the rates and budgets QuotaPlex keeps. See [per-caller rate limits](high-availability.md#per-caller-rate-limits). |
| **Admission** | The decision to let a request proceed: caller kind and identity at the access point, then quota when QuotaPlex is enabled. |
| **Scope** | A permission string in the caller's token, such as `llm:model:{model_id}` or `mcp:tools:{tool_name}`. |
| **Load-shedding lane** | One of three pools of request slots in an API process: `gateway` (model, tool, agent and telemetry traffic), `admin` (routes that need a role, a budget adjuster's grant or a shared secret) and `self_service` (every other route). The route decides the lane. See [load shedding](high-availability.md#load-shedding). |
| **Configuration fingerprint** | An opaque value per tenant and resource kind that changes with every write to that kind. A replica compares it to know whether the configuration it holds in memory is current. See [configuration fingerprints](persistence-contracts.md#configuration-fingerprints). |
| **Attempt receipt** | `execution.AttemptReceipt`: the lifecycle handle for one dispatch attempt. It records claim, final evidence and cleanup. The historical `execution.Receipt` name remains an alias. |
| **Reservation receipt** | `enforcement.ReservationReceipt`: the handle for admitted quota reservations. It is separate from provider completion or delivery acknowledgement; the historical `enforcement.Receipt` name remains an alias. |

### Fleet rollouts

| Term | Meaning |
| --- | --- |
| **Fleet rollout** | A saved tenant resource (`kind: fleet-rollout`, managed with `aiplex fleet rollouts`) that moves one approved enrollment bundle digest per operating system through an ordered list of rings, with its operator decisions. It records what each ring should have; an MDM product delivers the files. See [fleet rollouts](fleet-rollouts.md). |
| **Ring** | A saved tenant resource (`kind: fleet-ring`) naming a cohort of enrolled devices and the gate a rollout must meet before it moves past them. |
| **Retired (ring)** | A ring with `retired: true`. It accepts no new rollout, enrollment or device move, and existing references keep resolving. A ring is retired before it can be deleted. |
| **Preparing (rollout)** | The state a fleet rollout has from its first write until it is activated. It holds its ring and operating system claims but targets no ring and meets no gate. A repeated create finishes it. |
| **Enrolled device** | A saved tenant resource (`kind: fleet-device`) binding a pseudonymous device ID to one agent identity binding pinned at enrollment (the device credential), the principal that binding names, a ring and an operating system. It holds no hostname, serial number or user name. |
| **Enrollment ID** | A random identifier an enrolled device gets each time it is enrolled. A device's evidence is stored under its device ID and enrollment ID, so a re-enrollment starts with new evidence and a late write from the earlier enrollment cannot reach it. |
| **Device evidence** | The latest observation of each evidence kind for one enrolled device (`files`, `sign_in`, `inference`, `content_policy`, `network`), each evaluated separately. |
| **Device receipt** | A report sent to `POST /api/v1/fleet/receipts` by an enrolled device's credential or by a developer on that device. It is not an attempt receipt or a reservation receipt. |
| **Presence code** | A short-lived value returned to an enrolled device's report and written to a local file only the assigned OS user (or one configured group) can read. A developer's report presents it, which supports "this authenticated developer presented the code the device's last report wrote". It belongs to one enrollment, can be copied and presented elsewhere, and grants no API access. |
| **Named content-policy rule** | The `content_policy` on a fleet rollout: the hook, AIPlex policy revision, phase and rule that a content-policy rehearsal must match in the usage ledger record's hook results. Without it the rehearsal is generic. |
| **Content-policy claim** | What a verified content-policy rehearsal says. `hook_denied` is the generic claim, "a managed hook denied the exchange", and does not say which rule or why. `rule_matched` is the named claim: the named hook, revision, phase and rule matched. |

## Mutation and execution verbs

Use the following meanings in help, documentation and new commands. Existing
command names and wire fields remain compatible; a legacy spelling does not
change the operation's semantics.

| Verb | Contract |
| --- | --- |
| **Create** | Assert absence and write a new resource. `resources create` sends expected revision `0`; an existing record conflicts. It does not fetch and replace an existing record. |
| **Replace** | Replace the complete spec at a positive, explicit expected revision. `resources replace --expected-revision N` does not fetch a newer revision on the caller's behalf. Omitted spec fields are removed. |
| **Apply** | The CLI convenience path for a complete desired spec. `resources apply` reads the current revision when none is supplied, then performs one compare-and-swap write. A concurrent change conflicts. It is not a field merge. The legacy `put` spelling and the positional `<file> <revision>` form remain supported and print a note on stderr naming `apply`, `-f` and `--expected-revision`; a positional revision is pinned. |
| **Patch / update** | Describe the actual fields or domain transition being changed. Do not imply that a full-spec replacement merges fields. Existing commands named `update` retain their documented domain behavior. |
| **Delete** | Remove the named resource under its revision and policy preconditions; deletion retains the storage tombstone needed to prevent stale writers from recreating an old revision. |
| **Invoke** | Dispatch work to a configured provider, tool or agent through its authorized execution path. |
| **Record** | Submit reported evidence or history. `a2a delegations record` records caller-supplied delegation history; it never invokes the callee. `a2a delegate` remains a compatibility spelling for that recording operation; it is hidden from help and says on stderr that it only records. |
| **Validate** | Check syntax, shape and invariants. Validation alone establishes neither backend readiness nor permission to execute. |
| **Plan** | Produce a qualified proposal with its own scope, described below. A plan is not an execution acknowledgement. |

`revision` is the canonical resource compare-and-swap version. The server exposes
it through the resource record and HTTP ETag/If-Match contract. The Agent resource
keeps `resource_version` as a compatibility projection. New generic write commands
use `--expected-revision`; `--revision` remains an alias on `resources apply` and
`replace`. Supplying both is rejected. `clients register` is a full registration
replacement at the supplied revision, despite its historical name.

`--update` on `budgets create`, `access-points create` and `llm surfaces add` is
apply under a create spelling: the CLI reads the current revision and replaces the
whole spec, so fields not given again are removed. A revision is supplied, and
then pinned, by `--expected-revision` or by a file that is the record `get -o yaml`
or `-o json` prints: `access-points apply`, `budgets update -f` and
`budgets create --update` send a record's revision as it is instead of reading the
current one, and refuse a `--expected-revision` that differs from it.
`agents user-scopes set` is apply for a user's whole grant list; with a positive
`--expected-revision` it is replace, and with `--expected-revision 0` it is create.
Like `resources apply`, these commands and other full-spec writes such as
`access-points apply`, `identity user-providers apply`, `budgets update -f` and
`agents identity bind --replace`, print **Replaced** for a write at a positive
revision and **Created** when nothing existed. **Updated** is kept for commands that
change named fields of the record they read, such as `budgets update --amount`.

Top-level `aiplex apply -f` converges a manifest of instances, agents and routes, and
reports a differing route as updated: the manifest's backends, fallbacks and budget
replace the saved ones, while the saved cache TTL and rate limit, which a manifest
cannot express, are kept.

### Qualify plans by their effects

| Plan | What it describes |
| --- | --- |
| **Client configuration plan** | ClientPlex artifacts, service endpoints, credential references and version requirements. Building it does not write workstation files or verify live model access. |
| **Harness file-change plan** | Reviewed filesystem edits with ownership, preimages and undo information. Applying it checks that the reviewed files have not changed. |
| **Resource plan** | The proposed persisted resource spec and its revision precondition. |
| **Deployment / network plan** | Infrastructure objects or network changes for a named provider. |
| **Quota plan** | Reservations and exact accounting constraints admitted by QuotaPlex. It is not a deployment or client configuration proposal. |

## State, outcome and readiness

Domain state machines retain their native states. Presentation derives separate
**phase** and **outcome** dimensions and preserves the original state label.
New or unrecognized states remain unknown rather than inheriting a success color.

| Domain state | Phase | Outcome |
| --- | --- | --- |
| Delegation `completed` | terminal | success, as reported by delegation history |
| Skill invocation `success` | terminal | success, as reported by invocation history (the API also stores `success` for a report sent without a status) |
| Tape run `terminal` | terminal | unknown until outcome evidence establishes more |
| Accounting `settled` | terminal | unknown execution outcome; the accounting lifecycle is settled |
| Instance `running` | active | unknown terminal outcome |
| Instance `stopped` | terminal | unknown |

Execution evidence additionally separates **dispatch**, **protocol completion**,
**usage finality**, and downstream delivery errors. A successful transport status
does not by itself prove final usage. Final provider usage can coexist with a
client disconnect; that evidence still matters for settlement. Contradictory
evidence is rejected before it can release reservations.

Capability discovery separately reports **enabled**, **configured**, **ready**,
and **simulated**. `ready` describes a successful backend probe, never a grant of
authority. `simulated` explicitly identifies development behavior. See
[module availability](modules.md#operational-capabilities).

### Words from Branchyard

[Branchyard](branchyard.md) is a separate product that can use an access point as its model backend. Its words appear in that guide, in the `branchyard` federation preset and in usage tags. They keep Branchyard's meaning, and are written so they cannot be taken for AIPlex's.

| Term | Meaning |
| --- | --- |
| **Branchyard** | A separate product that runs several coding agents at once, each on its own git branch. It is not a plex and not part of AIPlex. |
| **Branch**, **turn** | In Branchyard, one coding agent's working copy and git branch, and one round of work on it. AIPlex sees them only as the tags `by_branch` and `by_turn` and as claims in a Branchyard token. |
| **Model gateway** (Branchyard's) | The loopback proxy Branchyard runs for each turn, which the harness calls instead of the provider. Written "Branchyard's gateway" or "the model gateway"; "the gateway" alone still means Envoy. |
| **Backend** (Branchyard's) | A named upstream of that model gateway in `branchyard.toml`. An access point is used as one. Unrelated to the backends of an LLMPlex route. |
| **Branchyard tenant** | The tenant inside a Branchyard server: its `by_tenant` claim and the `tenant` input of the `branchyard` preset. Not AIPlex's tenant, which comes from the verified identity. |
| **Turn token** | A short-lived token a Branchyard server signs for one turn. The one it presents to AIPlex carries `by_purpose = "aiplex"`. |

## Spelling

New text in the Console, the CLI and the docs uses American spelling: catalog, organization, behavior. Older pages still mix in British forms; change them when you edit them.

## Names that are easy to confuse

| These look alike | The difference |
| --- | --- |
| `aiplex who` and `aiplex whoami` | `who` lists every caller the API knows. `whoami` shows the identity this CLI is using. |
| `aiplex tools` and `aiplex tool-auth` | `tools` is for operators: a tool connection's credential type and which tools it allows. `tool-auth` is for a user: sign yourself in to a downstream tool. |
| `aiplex health`, `aiplex doctor`, `aiplex status` | `health` asks whether the API and its components answer. `doctor` checks your local setup and says what to fix. `status` summarises a deployed platform. |
| `aiplex connect` and "connection" | `connect` prints or writes client configuration for an access point. A connection is an upstream tool server or agent. |
| `aiplex connect --client branchyard` and a client | This target configures Branchyard’s model gateway to use an access point. Branchyard runs harnesses. Generating its configuration requires no ClientPlex registration. |
| `aiplex identity` and `aiplex agents identity` | The first configures how people sign in. The second binds an agent to its cloud workload identity. |
| `aiplex init` and `aiplex quickstart` | Both set up a cloud deployment: `init` is guided, `quickstart` runs end to end. Neither is the local path; that is `aiplex dev`. |
| `aiplex agents`, `aiplex a2a shared`, `aiplex a2a agents`, `aiplex a2a connections`, `aiplex who agent` | Five things called agents. `agents` (listed by `aiplex list agents`) manages OAuth agent registrations, the OAuth clients workloads sign in as. `a2a shared` manages shared agents, versioned definitions that run when invoked. `a2a agents` lists deployed A2A agent instances. `a2a connections` lists agent connections, saved endpoints of cloud agents. `who agent` shows callers of kind agent, found from agent identity bindings, access-point subjects and the usage ledger; a registration alone does not list an agent. |
| A tenant, an identity pool and a group | A tenant is the boundary a request belongs to, taken from its verified identity. An identity pool is the namespace an identity source verifies subjects into; a tenant can have several. A group is a membership qualified by the source that verified it. Membership never selects a tenant. |
| A funding account, the payer and a budget | A funding account is an `accounts` entry of the QuotaPlex policy that eligible callers may spend from. The payer is the one funding account selected for an attempt. A budget, saved with `aiplex budgets` or written as a policy rule, is a limit every matching attempt must fit; it does not pay. `aiplex quota balance` reads a budget counter by key, not a saved budget by ID. |
| `skills/bundle`, `skills/mcp_read`, and `io.modelcontextprotocol/skills` (SEP-2640) | `skills/bundle` is the REST bundle-pull operation (`GET /api/v1/skills/{id}/versions/{v}` and `/ap/{id}/skills/{id}/bundle`). `skills/mcp_read` is the governed MCP `resources/read` operation for `skill://<slug>/<path>` resources over aggregate `/ap/{id}/mcp`, advertised via the `io.modelcontextprotocol/skills` (`directoryRead: true`) capability in SEP-2640. Both record `plane=skillsplex`, `source=managed` usage records with canonical `resource_digest`. |
