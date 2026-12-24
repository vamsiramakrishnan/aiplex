# Enterprise tenants, groups and delegated agents

AIPlex has useful enforcement primitives for a controlled business-unit rollout:
verified identities, tenant-scoped resources, source-qualified groups, access-point
admission, content hooks and transactional quotas. A deployment for a large
multinational still needs explicit isolation, delegation and allocation design.
Creating tenant records, enabling WIF or adding replicas does not establish those
guarantees. This assessment describes the implementation checked on 4 December
2026; the proposed additions below are not existing configuration options.

## Current fit

| Requirement | Implemented boundary | Remaining work |
| --- | --- | --- |
| Several logical tenants | Verified grants select one tenant; modern resource, quota, usage and audit stores use tenant keys | Dynamic user/agent federation is wired to one deployment home tenant; independent tenant administration and trust discovery are incomplete |
| Different groups per tenant | Issuer/pool-qualified role bindings and source-qualified access-point/budget groups | Consistent directory enrichment across every authentication path, distributed revocation and a documented freshness bound |
| Different periods and amounts | Shared and per-principal/per-actor budgets, ancestors, multiple windows, rates and concurrency | Organization escrow requires a shared quota store and protected dispatch paths; independent-database allocation and exact event-time sliding windows remain open |
| Agents calling agents | Verified immediate actors and managed shared-agent trees with pinned children, bounded fan-out and optional per-run USD ceilings | External worker credentials and durable resumption |
| Mandatory inspection | Required access-point execution and tenant/surface/tool content hooks; generated fail-closed Envoy processing | The managed network must prevent direct provider/tool access; opaque work inside an external agent is not automatically intercepted |
| High availability | Shared transactional quota adapters for PostgreSQL/Firestore; durable recovery and contention tests | Target-service failover, realistic hot-account load, restore and native billing qualification |

See [enforced egress](enforced-egress.md), [identity configuration](helm-identity-config.md),
[quota coverage](quotaplex-execution-coverage.md) and
[production qualification](production-qualification.md).

## Choose the isolation boundary deliberately

Use a tenant for a real trust or operating boundary: independently administered
credentials, confidential data, residency requirements or a distinct business
unit. Use groups, projects, access points and budget accounts inside that boundary.
A directory group does not need its own tenant, identity pool or database.

The shared request policy accepts exactly one effective `aiplex:tenant:<id>`
grant, otherwise an operator-configured workforce domain mapping, then the
deployment's `AIPLEX_TENANT_ID`. Two distinct tenant grants
are ambiguous and are refused. Headers and body fields do not select a tenant.
One employee needing two tenants therefore needs distinct trusted tenant contexts;
granting both scopes to the same request is not a supported tenant switcher.

A shared deployment can serve several logical tenants with centrally configured
static identity sources and qualified role bindings. However, live user-provider
and agent-binding authentication each load the configured home tenant's registry.
Adding an IdP resource under another tenant does not activate its live verifier.
Several older administration resources are deployment-wide. See
[user federation](user-identity-federation.md) and
[agent federation](agent-identity-federation.md).

For independently administered divisions, the conservative deployment is a set of
cells: an API deployment, home tenant, storage boundary, provider/scanner identities
and execution ingress per trust boundary. Operate these cells through one reviewed
configuration pipeline. Separate projects/databases and tenant-specific secrets
must be provisioned explicitly; AIPlex does not create them from tenant metadata.

**Tenant status gates managed execution.** Registered `status: suspended` tenants
are refused at admission and dispatch, independently of quota and required
access-point mode. `AIPLEX_REQUIRE_REGISTERED_TENANT=true` also requires an active
home record; only an authoritatively absent home retains default compatibility.
Directory revisions fence waiting requests and quota replay. See
[tenant authority and suspension](tenant-authority.md) for migration, recovery,
coverage and the limits on already dispatched work.

`isolation_tier`, `allowed_domains` and `default_budget_usd` remain metadata;
configure the actual storage, tenant-mapping and budget mechanisms. Database row-level security, per-tenant schemas
and dedicated databases are not installed by the shared SQL adapter. See
[storage boundaries](storage-and-databases.md).

## Federation proves identity; policy assigns authority and funding

Keep these coordinates separate:

| Coordinate | Purpose |
| --- | --- |
| Human principal | Immutable issuer/pool/subject identity of the initiating person |
| Agent actor | Immediate workload actor asserted by the verified credential; its permissions and membership are evaluated separately |
| Tenant | Trusted request boundary |
| Group | Source-qualified membership used by a particular policy |
| Payer | The eligible funding account selected for an attempt |
| Constraints | Every applicable shared, principal, actor, parent and capacity limit |
| Upstream identity | The saved credential used to call a model, tool or scanner |

Google Workforce Identity Federation represents people and groups; Workload
Identity Federation represents workloads. Google maps `google.groups` to
pool-qualified IAM principal sets. AIPlex must map verified membership to its own
qualified group selectors; it does not automatically import Google IAM policy.
Use immutable group IDs, not display names or caller-supplied cost-center labels.
Sources: [Workforce concepts](https://docs.cloud.google.com/iam/docs/workforce-identity-federation)
and [group principal identifiers](https://docs.cloud.google.com/iam/docs/configuring-workforce-identity-federation).

A person in both Engineering and Project-X can be eligible to spend from Project-X
while still constrained by their personal, team and tenant caps. Membership does
not add two group balances together. Shared mandatory constraints remain additive.
Current saved budgets support explicit priority overrides for partitioned
per-person/per-actor defaults; that mechanism does not override shared parent caps.

For tokens without complete groups, use a trusted directory. The implementation
has provider directory resolution and a separate signed quota membership authority.
These are distinct integration paths: configuring quota membership does not enrich
IAM or access-point group authorization. Principal and actor membership evidence
remain separate; a human's groups do not become an agent's groups. See
[membership authority](membership-authority.md).

Revocation has a bound, not an instantaneous guarantee. Directory caches are local
to a replica and bounded to at most five minutes; explicit invalidation is also
process-local. Signed-claim groups can remain valid for the credential's lifetime.
IAM, access-point and default quota checks now share validation of the captured
group evidence, including identity binding and expiry. Current execution checks
refresh saved grants and reject tenant rebinding or loss of ingress authority.
A configured external quota authority is queried again through its bounded cache.
Access-point rechecks reuse the authenticated identity and do not refresh the IdP group view.
No distributed directory-event subscriber is started automatically. Set and
measure the end-to-end revocation objective, including IdP propagation, source
observation, cache lifetime and already-dispatched work. Google also documents stale group information in
[long-lived workforce sessions](https://docs.cloud.google.com/iam/docs/best-practices-workforce-identity-federation).

Do not perform a workforce token exchange on every agent hop. Google describes
workforce federation as capacity-modeled for human sign-in and documents a shared
organization token-exchange quota. Use workload credentials and appropriate
short-lived credential reuse for automated work. Preserving human context across
independently spawned agents requires the verified delegation-grant mechanism
proposed below; reported A2A history alone does not provide it.

## IAP does not currently preserve two independent identities

IAP can protect an application ingress. It does not force workstation egress or
implement the organization's allocation policy. In AIPlex's required-IAP mode,
the verified IAP assertion determines the application principal; a second
`Authorization` bearer is not independently authenticated and bound to that
principal. An IAP service-account broker therefore makes downstream requests the
broker's requests. It does not preserve a distinct employee principal for quotas.

Google's workforce-IAP integration currently passes subject/email and workforce
pool/principal identifiers, not a complete group list. Its documented constraints
include one workforce pool/provider per IAP application, no device-based access
levels for this profile and programmatic workforce access through Google service
accounts. Sources: [IAP with workforce federation](https://docs.cloud.google.com/iap/docs/use-workforce-identity-federation)
and [programmatic IAP authentication](https://docs.cloud.google.com/iap/docs/authentication-howto).

The current static IAP authentication path does not invoke the user-provider
directory enrichment path. An external quota authority can supply quota groups,
but that alone cannot make missing IAM/AP groups match. Per-user group control
behind a broker therefore needs a new, explicit dual-identity bridge: verify the
edge caller, separately verify the end user, authorize their relationship, bind
the result to one tenant/audience and derive all policy inputs from that result.
Never trust forwarded email, group or tenant headers as a substitute.

For an initial deployment, use IAP on administrative applications where its
identity contract fits. Execution clients can use the already supported direct
OIDC/workload authentication on a separately restricted gateway ingress. That
requires separate API deployments or independently configured authentication
boundaries: `AIPLEX_IAP_REQUIRED` applies to the API deployment, so another ingress
to that same required-IAP API does not enable bearer-only execution. Each boundary
still needs strong authentication and network restrictions; this is not permission
to expose an unauthenticated API.

## Enforce every applicable period in one admission

The following is an illustrative policy, not a shipped configuration or a claim
about any company's actual allocations:

| Scope | Example constraint | Period or basis |
| --- | --- | --- |
| Division tenant | USD 100,000 | Calendar month in `Asia/Seoul` |
| Project | USD 10,000 | Calendar month in `Asia/Seoul` |
| User | USD 40 | Calendar day in `Asia/Seoul` |
| User | USD 500 | Calendar month in `Asia/Seoul` |
| Agent | 200 calls | One-hour aligned rolling budget |
| Provider pool | 60 accepted requests/minute, explicit burst | Token bucket |
| Work class | 20 active attempts | Concurrency control |
| Root workflow | USD 5 across managed model descendants | Optional shared-agent `delegation.max_cost_usd` |

Saved budgets support up to eight simultaneous windows. Calendar periods include
hour/day/week/month, custom reset hour and monthly day 1..28. Fixed/anchored periods
and aligned rolling budgets are also implemented. Rolling accounting uses at most
32 sub-buckets; it is not exact event-by-event sliding history. Settled consumption
can age out up to one bucket earlier than an exact trailing-duration policy, so
these are not interchangeable hard-limit contracts. Outstanding exposure does not
disappear merely because a bucket expires. Ambiguous or missing DST reset instants
are refused rather than guessed. Define fiscal calendars and timezones explicitly;
quarter/year and arbitrary business-calendar primitives are not inferred.

At admission, every applicable cap must cover settled usage, existing holds and
the new bounded exposure. Checks and updates are one transaction. For a supported
budget window:

```text
available = allocation + authorized net transfers - settled usage - active holds
```

Money is integer/rational with explicit currency and scale. Each attempt pins its
window and price; settlement after midnight stays with that attempt's original
decision. Retries capable of another provider charge need separate attempts.
Unknown terminal usage retains exposure. A client disconnect, expired lease or
response blocked by inspection does not prove that provider spend was zero.
If a provider exceeds an attested exposure bound, the actual usage is retained as
overrun debt and affected token bindings can be quarantined. A reservation cannot
prevent an upstream service from violating its own bound.

The saved budget hierarchy and core funding accounts are different constructs.
Accounts select one payer; saved budgets provide the parent tree and multiple
simultaneous constraints. All applicable draws join the same admission transaction.
Cost accounting covers the configured metering profiles and prices, not every
charge on a cloud invoice. Model Armor, network and opaque remote-agent charges
need their own explicit accounting if they belong in a total-cost ceiling.

See [budgets](budgets.md), [quota core](quotaplex-core.md),
[allocation semantics](quotaplex-allocation-and-metering.md) and
[metering profiles](model-metering-profiles.md).

## A company-wide cap needs a separate allocation boundary

Quota transactions and engines are tenant-scoped. An account named `organization`
in two tenants creates two independent constraints. A shared database does not
turn them into a common company balance.

Two deployment choices are possible:

1. Put the budget hierarchy inside one tenant when logical policy separation is
   sufficient. This keeps parent and child checks in one transaction, but shares
   the administration/trust boundary and must fit the current hierarchy limits.
2. Use isolated tenants with disjoint, preallocated ceilings. If their allocations
   sum to at most the company's allowance and each tenant enforces its ceiling
   for the same meter/currency/period, the total is bounded. Reallocation must
   preserve existing consumption and outstanding exposure; simply copying unused
   dashboard balances between cells is unsafe.

Make the outer tenant ceiling unconditional in the core policy or prove that its
trusted selectors cover every protected attempt. A saved parent budget only
constrains requests that actually draw from it or a matching descendant.

A shared QuotaPlex store can now enforce an [organization allocation](organization-allocation.md)
across tenant partitions. Configure a common ceiling, currency, scale and period,
then assign disjoint allowances for each window. A decrease fences the tenant's
admission transaction and preserves consumed and held exposure before returning
capacity to the pool. Separate databases still need a cross-store allocation
protocol and coordinated disaster recovery.

## Recursive agents need executable delegation grants

Current identity carries the immediate delegated actor. Managed shared agents can
load pinned skills and invoke one model or delegated connection; selected in-process
nested calls share a concurrency permit while retaining independent request/rate/
spending accounting. The permit remains held until its final admitted descendant
finishes or is safely aborted.

Explicit `delegation.children` now runs a bounded tree of digest-pinned shared agents with optional transactional USD ceilings. The current verified actor and principal remain bound to the admitted access point. See [managed delegation](a2a-skills-audit.md#invoke-pinned-child-agents). `subagent_refs` and
`tool_refs` in a shared-agent specification are not consumed as a runtime spawning
loop. A2A delegation history validates reported relationships; it does not issue
child credentials, prove authorization, reserve descendant budgets or cancel
workers. See [reported history and managed agents](a2a-skills-audit.md).

Supporting separate agent processes would also require a broker to authorize each spawn and issue a short-lived grant
binding tenant, initiating subject, immediate actor, parent grant, root run,
permitted targets/actions, payer, expiry, policy revision and resource allowances.
The child must receive no more authority than the parent can delegate and the
child's own workload identity permits. Spending from all descendants must hit the
same root allowance as well as tenant/project/user/actor limits. Bound depth,
fan-out, total calls, elapsed runtime and active children separately. Counting one
workflow permit is not a limit on its simultaneous provider calls.

Nested OAuth `act` claims are not that grant protocol. RFC 8693 makes earlier
actors informational for resource access decisions; a trusted issuer must issue
the current token's effective authority. Do not independently union privileges
found in prior actors. Source: [RFC 8693, section 4.1](https://www.rfc-editor.org/rfc/rfc8693.html#section-4.1).

An external agent might perform ten internal model calls behind one A2A request.
The current request-count binding can meter that one exchange; it does not measure
those ten calls. To enforce their spend, force each billable child call through a
qualified gateway or require a verifiable upstream execution/metering contract.
Agent process environments and provider credentials must not create a direct path.

## Bounds and consistency that affect sizing

| Current bound or behavior | Consequence |
| --- | --- |
| 64 tenant policies / 1,024 exact host bindings | One configuration is bounded; do not assume unlimited tenant onboarding |
| 128 saved budgets per tenant / four hierarchy levels | Partitioned leaf budgets avoid a resource per employee; thousands of independent team budgets require a different composition |
| Eight windows per saved budget / 256 draws per demand | Overlapping groups and windows consume transaction fanout |
| 32 combined core budget/rate/concurrency/sharing rules | Compile and validate the intended policy before deploying it |
| 448 transaction records / 8 MiB touched-original plus staged payloads | These are safety limits, not tested throughput guarantees |
| Saved budget definition cache: five seconds, up to 30 additional seconds on transient refresh failure | Counters are atomic, but a changed saved budget is not instantly visible everywhere |
| Durable active-head fences for core policy/host generations | An old core configuration cannot silently continue after replacement |
| Per-caller ingress rate limit in one-minute windows (per replica, or shared with `AIPLEX_RATE_LIMIT_BACKEND=store`) and process-local routing caches | These are not substitutes for shared QuotaPlex rate/budget controls |
| Terminal outbox recovery; no default native provider-status resolver | Known evidence recovers automatically; unknown work retains exposure until trusted reconciliation |

Saved-budget structural edits are an allocation migration boundary. Changing its
unit/currency/scale, partition, period or window ID creates a new counter without
migrating old consumption and holds. Existing attempts settle their old plans;
reparenting does not retroactively debit the new ancestor. Restrict and review
these edits during an active period. The core policy's lineage protections do not
make every saved-budget edit a consumption-preserving migration.

Use PostgreSQL or Firestore as a shared backend candidate for replicas and qualify
the intended managed service. SQLite is implemented and durable for its local
deployment model; it does not establish a distributed multi-region store. Memory
is refused for production QuotaPlex. Measure realistic hot-parent contention,
admission p95/p99, transaction retries, directory latency, unknown holds, recovery
lag and provider/inspection latency separately. A replica count is not an SLA.

## Required work before broad enterprise enforcement

Prioritize the missing guarantees in this order:

1. Extend trusted tenant-context selection with live per-tenant federation routing.
   Managed execution already enforces active/suspended state and lifecycle revisions;
   deployment engines and external run runtimes need explicit integration.
2. Integrate independently sourced principal/actor/group views through an explicit
   trust contract, including the IAP identity bridge where required. Shared evidence
   validation does not make the external quota authority an IAM authority.
3. Extend in-process delegation grants to remote workers with authenticated issuance, revocation, and durable recovery.
4. Qualify shared-store organization escrow across replicas and define coordinated
   migration for saved budgets. Independent quota databases still require a cross-store
   allocation protocol. Each enrolled tenant has one organization pool and accounting
   period. Its saved group budgets can enforce up to eight overlapping windows.
5. Qualify the actual IdPs, clients, network perimeter, managed database and
   upstream profiles under concurrency, revocation, failure and recovery.

Acceptance tests should demonstrate cross-tenant refusal, same-named groups from
different sources remaining distinct, revocation on every replica within the
declared bound, simultaneous descendant spending without multiplied allowances,
stable accounting across period boundaries, no direct-provider bypass, and
conservative recovery after dispatch ambiguity. See the detailed
[production qualification runbook](production-qualification.md).
