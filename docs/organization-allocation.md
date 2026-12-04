# Allocate quota across tenants

Use an organization allocation when several independently administered tenant quotas must draw from one ceiling. Each tenant receives an absolute allowance in one accounting window. A deployment administrator can move unused capacity by decreasing one tenant's allowance and increasing another's. QuotaPlex applies each tenant's allowance in the same admission and settlement transaction as its group, principal, actor and project budgets.

## Configure the pool

Set `host.organization` in the deployment's `AIPLEX_QUOTA_FILE`. This enrolls every tenant policy in that host. An individual policy can instead set `policy.organization` when the host has no default. Hosts participating in the same pool must use the same transactional quota database and identical organization policy. Record the organization ID and database as part of the deployment inventory.

```json
{
  "id": "apac-engineering",
  "unit": "cost",
  "currency": "USD",
  "scale": 6,
  "limit": 100000000000,
  "period": {
    "kind": "calendar",
    "anchor": "2026-12-01T00:00:00+09:00",
    "calendar_unit": "month",
    "time_zone": "Asia/Seoul"
  }
}
```

This example allocates up to USD 100,000 per calendar month. A tenant drawing against it needs a money meter with that exact currency and scale, a price book for the managed operation and a bounded exposure. An unavailable price or unsupported binding refuses the call. Other supported units are `requests` and `tokens`. The pool supports nonoverlapping fixed, anchored and calendar windows. Every window starts unfunded. Provision the next window before its boundary. Group budgets may independently enforce shorter or longer periods.

Enable a new organization on an existing deployment with a new tenant policy revision and the usual expected digest. Upgrade all dispatch-capable replicas before activation. The new admission starts with zero available for each tenant until it receives a grant. The dispatch fence refuses an existing, unclaimed attempt admitted before enrollment. Work dispatched before cutover continues under its original accounting. Drain or qualify those outstanding attempts before promising a ceiling that includes earlier spend. Every participating cell needs its billable traffic routed through protected QuotaPlex bindings. Separate quota databases, opaque provider-internal work, unsigned receipts, and unmanaged traffic fall outside this pool.

The shared store pins the organization's definition when the policy is activated. Replicas with conflicting units, limits or window definitions fail activation. An enrolled tenant cannot remove or switch an active pool by loading a later policy revision. After a fixed pool ends, an explicit higher policy revision may switch the tenant to a new pool with a disjoint fixed period. Changing a recurring pool's currency, ceiling or calendar requires a separately reviewed migration.

## Assign a tenant allowance

Organization operations require the deployment-scoped administrator role plus the current `aiplex:quota:organization:read` or `aiplex:quota:organization:allocate` grant. A tenant administrator cannot spend another tenant's capacity. The grant recipient must be configured on the host serving the administration call. Execution resolves the tenant from verified identity.

```sh
aiplex quota organization get displays
aiplex quota organization set displays --window-start 2026-11-30T15:00:00Z --expected-revision 0 --amount 20000000000
aiplex quota organization get displays --window-start 2026-11-30T15:00:00Z
```

The write assigns USD 20,000 to `displays` for December in Seoul. `get` returns the window start, organization allocation total, unallocated capacity, tenant grant and current revision. Pass that exact start on every write. Use revision zero for a new grant. An unchanged retry using the same revision and amount returns the previous decision. A later revision prevents a stale command from reviving an older amount.

The HTTP surface is `GET|PUT /api/v1/quota/organization/allocations/{tenant}?window_start=<RFC3339>`. GET defaults to the current window. PUT takes an explicit window, `If-Match: "<grant revision>"` and a body such as `{"amount":20000000000}`. An amount always denotes the resulting absolute allowance. A successful PUT returns the grant and its ETag.

## Transfer and recover

1. Read the donor's grant. Lower its allowance with the current revision. A reduction below consumed usage plus outstanding holds returns `409 ORGANIZATION_EXPOSURE_HELD`. The prior allowance stays active. Read the new revision before a further change.
2. Raise the recipient's allowance with its own current revision. Simultaneous administrators compete for the same unallocated pool. Excess allocations receive `409 ORGANIZATION_CAPACITY_EXCEEDED`.
3. If an administrator loses the response or a replica stops, the quota recovery worker resumes pending allocations from its durable index. To inspect or resume one immediately, read the grant. For a `pending` grant retry the requested amount with `--expected-revision <pending revision minus one>`. Any administrator with the current allocation grant can resume. Resume works after the window closes. A new change requires an active or future window.

Increasing an allowance reserves capacity in the organization database before publishing the higher tenant limit. A reduction fences concurrent tenant admissions and checks their committed balance before returning capacity to the pool. Until both sides acknowledge the change, the pool retains the larger amount. An interrupted transfer can temporarily strand unallocated capacity. A timeout, replica restart, policy refresh or lost client never releases a possibly dispatched hold. Late settlement uses the originally admitted window. Provider overruns remain recorded as debt and can exceed the original bound. Budget units and upstream cost evidence must cover the actual charge for a hard spend claim.

The durable allocation protocol uses the existing QuotaPlex store transactions. Local race tests exercise competing tenants, retry after an interrupted increase and decrease, unknown dispatch and settlement. The mounted API and managed admission are tested together across a SQLite database reopen. The same HTTP and admission assertions passed on a local PostgreSQL 17 server using independent connections. Qualify the shared production database under your own contention, failover and restore workload. Restoring tenant allocation state and the organization pool to inconsistent points can violate conservation.
