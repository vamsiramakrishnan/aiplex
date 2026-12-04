# Tenant authority and suspension

The API selects a tenant from verified access and deployment configuration, then
checks its directory state before managed execution. It pins that admission to
the verified principal, actor, handler and directory revision. Model, tool and
agent transports recheck it before dispatch, including after hooks, queueing and
credential acquisition. These checks do not depend on enabling QuotaPlex or
requiring access-point routes.

This is an admission boundary for work managed by this API. Suspending a tenant
does not cancel an already dispatched stream, stop an external agent's private
work, revoke a provider credential, or terminate an existing deployment. Network
egress enforcement and provider-side controls remain necessary. See
[enforced egress](enforced-egress.md) and the
[enterprise assessment](enterprise-enforcement.md).

## One tenant selection policy

The server constructs an immutable `auth.TenantPolicy` at startup and shares it
across connected handlers, run views, deployment-scope authorization and the
Envoy identity check. Selection uses the following precedence:

| Priority | Trusted source | Behavior |
| --- | --- | --- |
| 1 | Effective `aiplex:tenant:<id>` scope | Exactly one canonical tenant ID; repeated identical grants are allowed. Distinct IDs or malformed tenant grants are refused. |
| 2 | `AIPLEX_DOMAIN_TENANT_MAP` | An operator-configured mapping of the verified workforce domain. A workload credential cannot select a tenant merely by carrying an `hd` claim. |
| 3 | `AIPLEX_TENANT_ID` | Deployment home for an otherwise verified identity. |

The domain map is a comma-separated list such as
`engineering.example=engineering,research.example=research`. It is read at
startup. Conflicting entries for the selected domain are ambiguous; a valid
explicit tenant grant takes precedence over the domain map. Invalid configuration
is rejected at startup. A missing verified access snapshot cannot inherit the
production home tenant.

Tenant IDs in request headers, query parameters, JSON bodies, workflow tags or
unsigned claims do not participate. A directory entry's `allowed_domains` field
does not populate this map. A user who needs several tenant contexts must obtain
one trusted context per request; granting two tenant scopes is not a switcher.

Local development retains its explicit anonymous path only when development
mode and the server's private development context are both present. Its default
home is `development`. The production server always wires the tenant policy,
lifecycle gate and current-access resolver. Embedded API handlers must wire these
explicitly if they want the same guarantees.

### Migration from separate resolvers

Previously, run views recognized the domain map while connected execution used
explicit scopes or home. They could disagree about the same caller. Now a mapped
workforce domain selects the same tenant across those surfaces. A foreign mapped
tenant also fails deployment-wide administration checks, just like a foreign
explicit grant. Conversely, a verified caller with no explicit/domain selection
uses the configured home in run views as well as connected execution.

Audit domain mappings and role bindings before rollout. The `AIPLEX_REQUIRE_TENANT`
legacy run-view setting is not a tenant override and does not disable this policy
or the execution lifecycle gate. Envoy's returned tenant is attribution from the
same policy; its `allowed` response authenticates identity and does not replace
the API's resource grants, access-point checks or lifecycle admission.

## Register and suspend tenants

Every registered tenant must have a valid directory record with explicit
`status: active` to admit managed execution. `status: suspended` denies it.
Malformed records, store failures and expired read deadlines fail closed.
Lifecycle reads have no positive decision cache in the API gate.

| Directory state | Default configuration | `AIPLEX_REQUIRE_REGISTERED_TENANT=true` |
| --- | --- | --- |
| Registered, active | Admit subject to other policy | Admit subject to other policy |
| Registered, suspended | Refuse | Refuse |
| Configured home, authoritative record absence | Allow legacy home compatibility | Refuse |
| Any other unregistered tenant | Refuse | Refuse |
| Unavailable or invalid directory record | Refuse | Refuse |

The default flag is `false` for existing single-home installations. It never
turns suspension off. Enterprise deployments should register their home and
foreign tenants, then enable the flag:

```yaml
api:
  requireRegisteredTenant: true
  requireAccessPoint: true
```

The equivalent environment variable is
`AIPLEX_REQUIRE_REGISTERED_TENANT=true`. Access-point enforcement is an independent
setting. Use it when all managed execution must carry a reviewed access-point
admission, rather than relying only on direct surface/connection grants.

Authorized deployment administrators manage the directory through
`PUT /api/v1/tenants/{id}`. For creation, omit `If-Match` or use the existing
create convention. For an update, read its current `ETag` and send that exact
revision in `If-Match`. Preserve the full desired specification: the endpoint
replaces the specification; it is not a status-only patch. To suspend, write the
same desired specification with `status: suspended`. To reactivate, read the new
revision and update it to `active`.

Tenant registration and reactivation remain available to authorized administrators
when home execution is blocked. Read-only configuration, audit, local usage and
quota reconciliation are not blanket-disabled. The configured home cannot be
deleted, including while suspended: deleting it must not restore legacy
missing-home admission. The API does not auto-create or resurrect a home entry.
Direct database deletion bypasses these administration invariants and is not a
supported lifecycle operation.

In the Console, **Edit** reads the tenant before opening its form, and opens it
only when the response's strong `ETag` names the record's revision. A missing or
changed `ETag` (for example from a proxy that compresses responses) or an
incomplete record is shown as the reason the form did not open. A status
change preserves fields such as tags and the exact decimal budget hint. If the
API returns `TENANT_VIEW_UNAVAILABLE` after saving, the Console shows the
committed revision when available. **Reload latest version** reads the tenant
again before allowing a further edit. An unavailable tenancy mode in `whoami`
appears as **Tenant mode unknown**.

## Dispatch and replay rules

Admission captures a private proof containing the tenant's directory revision.
Internal access-point delegation and managed child requests carry that original
proof; they do not silently re-admit after a lifecycle change. Every later check
requires the same tenant, principal, actor and handler, with the gate that issued
the proof. Caller-supplied headers cannot manufacture it.

Any directory revision change invalidates a waiting request, including a metadata
edit or suspend/reactivate sequence. This conservative rule prevents a replica
that missed the suspended interval from accepting a request admitted before it.
The caller must submit a fresh request under the current revision. A suspension
seen at dispatch is refused even if the request already passed a request hook or
obtained a credential. Provider acquisition already in progress may finish, but
the final check prevents the subsequent provider send.

Coverage includes direct native model requests, client gateway requests,
access-point model routing, managed MCP calls and discovery, and native/shared
agent invocation. Model callbacks also cover cache delivery and managed session
dispatch boundaries. A long-running stream already sent upstream is not
continuously reauthorized. Provider polling/cancellation through these managed
transports remains a credential-bearing request and is subject to admission.
Separate deployment engines and external run runtimes need their own lifecycle
integration; this gate does not claim to stop all organization activity.

For embedded tool gateways, `toolexec.Options.BeforeDispatch` also runs for
`tools/list` and discovery retries. There is no requested tool name on that path;
use `List.Authorize` and visibility filtering for discovery grants. Discovery
remains unmetered and does not acquire a tool-call quota lease.

When QuotaPlex is enabled, the admitted tenant ID, registration state and directory
revision enter the immutable configuration digest **before** attempt and queue
fingerprints are computed. A new HTTP request cannot reuse a retained attempt
from an older lifecycle generation. Same-generation idempotent replay retains
its existing behavior. Retained queue entries are fenced as well. Reusing the
old attempt key from a fresh HTTP request returns the existing
`409 QUOTA_ATTEMPT_CONFLICT`; an already-admitted request's lifecycle recheck
returns `409 TENANT_CHANGED`.

Settlement remains bound to the original plan. Suspending a tenant does not
erase exposure, refund ambiguous work, redirect funding or prevent accounting
for a response already dispatched. A revision conflict is not evidence that
previous provider work did not happen: inspect the original attempt receipt
before retrying an ambiguous operation with a different idempotency key.

## Current authority and group evidence

Final dispatch resolves current access and requires the original principal,
actor and tenant. The verified credential's expiry, and any bound certificate
expiry, must still be valid even for manual grants without quotas. Missing signed
expiry refuses execution. The current grant set must still cover every captured ingress
scope and retain each captured role. Added permissions are allowed; a removed
role or narrowed scope requires a fresh request, even if the individual operation
might fit a narrower grant. Per-operation authorization still applies.

IAM bindings, access-point subjects and default quota membership share
`auth.VerifiedIdentityGroups`. It checks the identity's issuer/pool/subject,
canonical principal, captured groups and evidence expiry. Modified, missing or
expired evidence is unknown; it cannot satisfy a group constraint. A valid empty
group view remains different from missing membership evidence. Trusted embedded
adapters that explicitly construct evidence-free identities retain their prior
contract; network verification always attaches verification evidence.

Sharing and tool-rule authorization use the same evidence checks. This does not
combine independent authorities. Configuring an external quota
membership service does not grant its groups IAM roles or access-point access.
Human and agent memberships remain distinct. The current-access check refreshes
saved grants against the captured identity; it does not fetch new IdP groups on
every dispatch. Signed groups remain usable within the verified lifetime and
directory evidence within its own expiry. The IAP dual-identity bridge, dynamic
per-tenant IdP routing and distributed directory invalidation are separate work.

## Stable refusal semantics

Native APIs retain these HTTP statuses and error codes; access points preserve
the code in their protocol-specific error form or `X-Aiplex-Error-Code` header.

| HTTP | Code | Meaning and recovery |
| --- | --- | --- |
| 403 | `TENANT_REQUIRED` | Invalid/missing tenant authority or a substituted internal admission proof. Obtain a valid trusted context. |
| 403 | `TENANT_NOT_REGISTERED` | Registration is required for the selected tenant. An authorized administrator must register it. |
| 403 | `TENANT_SUSPENDED` | Directory explicitly denies new managed execution. Reactivation is an administrative action. |
| 409 | `TENANT_CHANGED` | The captured directory generation is stale. Start fresh admission; retain prior execution receipts. |
| 503 | `TENANT_UNAVAILABLE` | The directory cannot establish valid current state. No provider dispatch is authorized. |
| 503 | `TENANT_VIEW_UNAVAILABLE` | A directory write committed, but its detail projection could not be read. The response keeps the committed ETag; reload before retrying. |
| 403 | `AUTHORIZATION_CHANGED` | Principal, actor, tenant or captured grant coverage changed. Reauthenticate/re-admit as appropriate. |
| 503 | `AUTHORIZATION_UNAVAILABLE` | Current access lookup failed. Do not display this as revoked permission or empty data. |

These errors do not disclose raw directory/store diagnostics. Tenant admission
does not add new runtime meaning to `isolation_tier`, `allowed_domains` or
`default_budget_usd`: database isolation, domain selection and budgets still
require their actual configured mechanisms.

Tenant detail reads also refuse unverifiable directory, inventory, usage or
audit data. A failed count is not zero, truncated usage is not a complete daily
summary, and a failed directory read is not an active unregistered tenant.
Status and ETag come from the same record snapshot. The legacy string-only
tenancy-mode callback returns an empty value for unknown; consumers must not
label that value as single-tenant mode.

## Evidence and qualification

Hermetic regression tests exercise real HTTP routing and loopback credential
exchange, including suspension while an STS call or content hook is blocked,
suspend/reactivate before dispatch, proof substitution, typed discovery failures,
direct and scheduled quota replay, and original-plan settlement. Shared SQLite
connections test visibility and revision fencing across gate instances and
restarts. Production-router tests cover registration, suspension, protected home
deletion and administrator recovery in both flag modes.

These tests establish implementation behavior. They do not establish a managed
database's replication/read-consistency guarantees, fleet rollout completeness,
provider cancellation, or an organization-wide revocation SLA. Run the
[production qualification](production-qualification.md) checks against the chosen
store and deployment topology. Every API replica must run the gate; an older
replica remains an execution path until drained or isolated.
