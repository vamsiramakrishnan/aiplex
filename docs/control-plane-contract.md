# Control-plane contracts and SDK boundaries

`schemas/control-plane/openapi.json` is the checked wire contract for access
points, budgets, usage queries, capability availability and the [Fleet
routes](fleet-rollouts.md#routes). It describes 33 operations: 17 for access
points, budgets, usage, inspection and capabilities, and 16 for Fleet. Each has a
stable operation ID, request and response shapes, query parameters, revision
headers and access-policy metadata. It is a declared subset of the API; routes
outside that manifest are not covered by this artifact. The [Fleet
operations](#fleet-operations-and-preconditions) are in the contract and have Go
SDK methods. The Python and TypeScript SDKs have no Fleet convenience methods
yet; they reach the routes through their transports.

## Source and regeneration

The runtime Go DTOs remain the source of truth. The operation manifest in
`tools/controlplanecontract/main.go` declares the HTTP boundary and client method
names. The generator uses `github.com/google/jsonschema-go/jsonschema` to derive
wire fields from the actual Go types, including the access-point caller view and
usage detail response. It reads the usage handler's allowed filter inventory, so
a changed filter cannot silently leave a stale checked-in schema.

`openapi-typescript` generates TypeScript wire DTOs from that schema. The SDK's
public `wire` subpath exports these types. Console's access-point, budget and
usage adapters consume them; they no longer keep independent copies of those
complete server specifications. Python's existing dataclass API and Go's client
types remain maintained APIs, checked against the same schema and fixtures.

From the repository root:

```bash
go run ./tools/controlplanecontract
npm --prefix sdk/typescript ci
npm --prefix sdk/typescript run generate:contract

go run ./tools/controlplanecontract --check
go test ./tools/controlplanecontract ./sdk/aiplex ./cmd/aiplex-api
npm --prefix sdk/typescript run check:contract
npm --prefix sdk/typescript run build
npm --prefix sdk/typescript test
python -m pip install -e './sdk/python[test]'
python -m pytest sdk/python/tests
```

The generation command also derives nested canonical-key inventories for TypeScript and Python. These reject alternate-case and Unicode field aliases that Go would treat as modeled fields, while retaining genuinely unmodeled extensions.

Each manifest entry can also declare its `If-Match` semantics, whether its success
response carries an `ETag`, and the refusals it documents; see [Fleet operations
and preconditions](#fleet-operations-and-preconditions). An operation names a
client method per language only when that method exists: `x-aiplex-clients` lists
the languages that have one and leaves out the rest.

Commit the generated artifacts when changing a covered DTO or operation. Do not
hand-edit generated artifacts. The generator checks schema freshness; the
TypeScript check compares generated declarations byte for byte. The API test
resolves each declared operation through the mounted router and verifies its
explicit access and tenant-scoping policy. Client checks verify declared method
coverage and realistic shared replacement fixtures in all three SDKs.

The schema checks structure. Server validation still owns CEL compilation,
reference resolution, membership, trust, prices, quota requirements and tenant
identity. Schema validity and capability metadata never authorize a request.
Some semantic combinations, such as legacy versus named budget windows, require
server validation beyond the generated structural schema.

## Complete replacements and forward compatibility

Access-point and budget PUTs replace the saved specification. They are not PATCH
operations. Omitted policy fields can remove policy, so a client must preserve
unmodified fields or refuse an unsafe replacement. Writes use the revision read
from the server; `If-Match: 0` creates. A stale write returns `REVISION_CONFLICT`.
Persisted revisions are nonnegative integers bounded by the signed 64-bit store
range. Deletes require a positive current revision.

Python and TypeScript access-point models now expose every current server field:
agents, skill and agent trust tiers and rules, model routing and response cache,
tool rules, project, labels and telemetry controls. They retain unmodeled fields
at their original object locations. An edit to a modeled field wins over its
old raw value; clearing a field cannot restore the old value through a raw merge.
Case variants of canonical fields are rejected or excluded from extension
merging because Go's JSON decoder otherwise treats them as the same field.
Nested extensions travel with their object, not an array position.

Python budget models cover named windows, custom reset fields, provider/model
selectors, partitioning, precedence and tool/agent/skill accounting switches.
Budget nulls and explicit empty collections remain distinct on the wire.
TypeScript budget specifications use generated snake-case wire fields and retain
the complete decoded object, including nulls and unmodeled fields. This server
version rejects unsupported specification fields; retaining an extension is for
compatibility with a server version that supports it, not permission to bypass
server validation.

Go's AccessPoint keeps top-level extensions in `Extra`. A decoded specification
with an unmodeled nested field retains an inspectable defensive copy through
`UnknownNestedFields()`. `PutAccessPoint` and `json.Marshal` refuse that typed
replacement before HTTP, with upgrade/raw-resource guidance. They do not guess
how to merge policy extensions after array edits. A freshly constructed spec is
an intentional replacement.

Go's `Budget` remains an alias of `budgets.Budget` for source compatibility.
Typed `BudgetRecord` reads refuse an unmodeled specification field, including
nested fields, before returning a reduced object. Use `GetResource` and
`PutResource` with the `AccessPoints` or `Budgets` kind for a complete raw
specification, or upgrade the SDK. The raw escape hatch still requires the
current revision and server validation; it is not a policy bypass.

## Fleet operations and preconditions

The Fleet manifest entries are `listFleetRings`, `getFleetRing`, `putFleetRing`,
`deleteFleetRing`, `listFleetRollouts`, `getFleetRollout`, `putFleetRollout`,
`deleteFleetRollout`, `getFleetRolloutStatus`, `decideFleetRollout`,
`listFleetDevices`, `getFleetDevice`, `enrollFleetDevice`, `updateFleetDevice`,
`deleteFleetDevice` and `submitFleetReceipt`. Their paths are the mounted routes
under `/api/v1/fleet`, and `TestControlPlaneContractMatchesMountedRoutesAndPolicy`
checks each against the router and the route policy (reads need the operator
access, changes and decisions the administrator, receipts any verified caller;
the receipt handler then checks the credential against the receipt's origin).
The schemas come from the Go types in `pkg/fleet`; `fleet.DeviceDetail`, the
response of `getFleetDevice`, is the type the handler and the Go SDK both use.

Each operation declares what the server will refuse before it changes anything.
The generator emits it as `x-aiplex-preconditions`, a list of `{code, status,
when}`. Every code is one a handler sends for that operation, and a test fails
when a listed code appears in no handler. The list is for the refusals a caller
can act on; it does not repeat the generic 401 and 403 answers. Operations that
predate the list, such as access points and budgets, do not carry one.

The `If-Match` semantics are a manifest field, not a rule applied by method:

| Semantics | Used by | Meaning |
| --- | --- | --- |
| none | reads, enrollment, receipts | no `If-Match` parameter |
| `create-or-replace` | `putFleetRing`, `putFleetRollout` (and access points and budgets) | absent or `0` creates; a positive revision replaces only if it is current |
| `required` | every delete, `updateFleetDevice`, `decideFleetRollout` | missing or `0` is 428 `REVISION_REQUIRED`; a stale value is 409 `REVISION_CONFLICT` |

A rollout create (`putFleetRollout` without a positive `If-Match`) is not a plain
write: it saves the rollout as `preparing`, takes the ring claims and activates it
in one revision-checked write, so the response is the active rollout at revision
2. Repeating the same create resumes an interrupted one. A decision is a POST that
needs the rollout's current revision. A promotion that leaves a ring whose gate is
not met is 409 `FLEET_GATE_UNMET` with the gate result in `details.gate`, unless
the request sets `override_gate` with a reason. Fleet answers a stale revision
with 409, like access points and budgets. The `ETag` is the quoted revision on
every Fleet read, write, enrollment and decision that returns a record.

A receipt is keyed by its `receipt_id`. Sending the same receipt again returns the
stored result with `replayed: true`; clients key on `replayed`, because `applied`
stays as it was recorded for the first send. The same `receipt_id` with a
different body is 409 `FLEET_RECEIPT_CONFLICT`.

### Fleet fixtures

`schemas/control-plane/testdata/fleet.json` holds four scenarios. Each step names
who sends it, the request, and what a client must see: status, `ETag`, AIPlex
error code and the body fields that matter, plus the full recorded response and
the handler that sends it.

| Scenario | What it shows |
| --- | --- |
| `create_read` | create a ring with `If-Match: 0` and a rollout with no `If-Match`, then read the rollout: `ETag`, revision 2, active, the create and activate decisions |
| `stale_if_match` | replace a ring, replace it again with the old revision (409 `REVISION_CONFLICT`), and delete without `If-Match` (428 `REVISION_REQUIRED`) |
| `receipt_replay` | the same device receipt twice (`replayed: true` the second time) and a changed body (409 `FLEET_RECEIPT_CONFLICT`) |
| `refused_promotion` | a promotion with an unmet gate: 409 `FLEET_GATE_UNMET` with `details.gate`, and the rollout unchanged |

Four tests read the file, so it cannot drift:

- `TestFleetSharedContractFixture` (`internal/api`) runs every step through the
  real router and handlers and requires the whole response to equal the recorded
  one. `AIPLEX_UPDATE_FLEET_FIXTURE=1` rewrites the recorded responses; review the
  diff before committing. The device presence code is a placeholder in the file.
- `TestSharedFleetFixtureMatchesGeneratedSchemas` (`tools/controlplanecontract`)
  validates every request and response body against the generated component
  schema.
- The Go SDK test decodes each response with the typed methods and checks
  `IsRevisionConflict`, `IsRevisionRequired` and `details`.
- The TypeScript and Python tests replay each response through `httpRequest` and
  `Client._request` with a mocked transport. The route-conformance tests cover the
  operations that name a method for that language. Every operation without one
  must be a Fleet operation that a shared scenario covers or that the test lists,
  so a new operation cannot appear unclassified.

What is not covered: the fixtures run against the in-memory store and a frozen
clock, not against Firestore or a live deployment, and no scenario sends a
Fleet request with a Python or TypeScript convenience method, because none
exists. Those methods are a separate, smaller change.

## Refusals in every client

The Go, Python and TypeScript SDKs and the Console's shared transport decode a
refused call the same way. `schemas/control-plane/testdata/errors.json` holds
responses the API sends today, with the handler that sends each; every SDK's
tests read it.

| Field | Read from | Go | Python | TypeScript |
| --- | --- | --- | --- | --- |
| Code | the body's `code`, else a nested `error.code`, else the `X-Aiplex-Error-Code` header, else `unknown` | `Error.Code` | `AiplexError.code` | `code` |
| Request ID | the body's `request_id`, else `X-Aiplex-Request-Id`, else `X-Request-Id` | `RequestID` | `request_id` | `requestId` |
| Wait | `Retry-After`, as seconds or an HTTP date | `RetryAfter` (duration) | `retry_after` (seconds, `None` when absent) | `retryAfterMs` (`null` when absent) |

A stale revision is the code `REVISION_CONFLICT`. Its status depends on the
resource: access points, budgets and the other revisioned resources answer 409;
configuration objects (agents, model routes, role bindings, user scopes),
tenants and alert webhooks answer 412. A client decides on the code:
`IsRevisionConflict` (Go), `is_revision_conflict` (Python) and
`isRevisionConflict` (TypeScript, also exported from `@aiplex/sdk/transport` for
the Console) are true for `REVISION_CONFLICT` with either status, and for a 412
that carries no code. Every other 409 is false: `QUOTAPLEX_REQUIRED`,
`BUDGET_HAS_CHILDREN`, `ALREADY_EXISTS`, `ROUTE_IN_USE` and the rest are not
resolved by reading the current revision and sending the same change again.

A write that sent no revision is 428 with `REVISION_REQUIRED` (budgets and
revisioned resources) or `PRECONDITION_REQUIRED` (configuration objects).
`IsRevisionRequired`, `is_revision_required` and `isRevisionRequired` are true
for both codes, and for a 428 with no code.

None of the SDKs retries a refused call. `Retry-After` is reported so a caller can
decide; it is present on `429 RATE_LIMITED` and on some 503 answers.

The CLI follows the verb (see [naming](naming.md)). After a stale revision,
`apply` without a pinned revision says to run it again, because it reads the
current revision; `replace`, `create` and any command given `--expected-revision`
or `--revision`, or a file that is a record carrying its revision, say that running
it again sends the same revision. `create --update` is apply under a create
spelling, so its conflict is not answered with "create only creates": without a pinned
revision it says to run the command again, which reads the new revision. A pinned
`--expected-revision 0` that meets an existing resource says that it already exists.
All exit 5.

## Exact values and unknown observations

Costs and budget amounts remain exact strings. Python integers and Go int64
values retain their precision. The shared TypeScript JSON transport uses
`lossless-json`; integral decimal tokens outside JavaScript's safe integer range
become `bigint`, and `stringifyJSON` writes them back as JSON numbers. Decimal or
exponent spellings that would round into an unsafe integer are refused. Typed
SDK fields that publicly return `number`, including revisions and counts, refuse
unsafe values instead of rounding them; use a raw exact-value adapter or Go/Python
for those values. Static OpenAPI integer declarations alone do not guarantee
JavaScript runtime precision.

The Console usage adapter retains its established exact-integer string view. Its
quota editor uses the same parser in a stricter mode that admits only decimal
integer lexemes in the browser-safe range, with actionable refusal guidance.
The shared parser replaces the separate hand-written numeric JSON token scanners.

Missing usage, cost, latency observations and caller-group membership remain
unknown. In particular, missing/null `caller_groups` and a verified empty list
are different values. Explicit `false` and zero filter values are preserved.
Empty request, client-request, parent-request and trace correlation IDs are
rejected rather than expanding an intended exact query into a broad query.

For telemetry acknowledgement verbs, omission, null and an empty list currently
all select server defaults. Preserving their wire shapes does not change that
server behavior.

## Enumeration and caller scope

Existing access-point and budget List methods keep their legacy array API. New
explicit Page methods send `limit` (1–1000, default 100) and optional `cursor`,
and return `records`, optional `next_cursor` and optional `scanned`. Continue
while a cursor exists, including after an empty page. `scanned` is backend work,
not a total match count. Usage summaries expose work/truncation metadata instead
of presenting a bounded scan as a complete result.

Operators receive full access-point records. Other admitted callers receive
reduced views containing identity, display name and server-built endpoints.
`listVisibleAccessPoints` / `list_visible_access_points` and the corresponding
Go methods accept those views; their Page variants do too. Typed editable-record
methods require operator access. A caller-view page omits scan counts and never
uses a denied resource's ID in its continuation. If bounded visibility scanning
cannot produce a safe continuation, `ACCESS_POINT_PAGE_UNAVAILABLE` is a 503
error, not an empty successful final page.

Capability clients expose `listCapabilities` / `list_capabilities` /
`ListCapabilities`. Metadata distinguishes ready, simulated, disabled and
unavailable. Contradictory readiness is rejected. Simulation is explicit, never
reported as ready. Server authorization still runs for the requested operation.

## Shared browser mechanics

`@aiplex/sdk/transport` owns resource-path validation, query encoding, revision
headers, exact JSON, safe error envelopes, cancellation and redirect refusal.
`@aiplex/sdk/sse` wraps `eventsource-parser` for UTF-8, BOM, CR/LF/CRLF framing,
multiline data and bounded buffering. It limits an unfinished event to 1 MiB of
decoded characters and discards an event not terminated before EOF. Hooks own
reconnection and polling policy; there is no automatic SDK retry policy.

The Console adapter owns local storage, session invalidation and browser policy.
The shared modules read no browser session state. Credentials stay in headers;
redirects are refused and diagnostics redact token values. Request timeout and
caller cancellation cover response-body decoding and streaming. `withSignal`
creates a TypeScript SDK view for a caller-owned `AbortSignal`.

The Console depends on the repository SDK package. `npm --prefix console ci`
installs the SDK's declared dependencies and builds its exports in lifecycle
hooks, so direct `npx tsc --noEmit` from `console/` works on a fresh checkout.
Console build/dev/test hooks refresh SDK exports after source edits. This applies
to the existing Makefile and release build paths as well; no untracked prebuilt
SDK artifact is required.

## Editor safeguards

The access-point form preserves routing, cache, rules and extensions while
editing supported fields. Backend routing is kept as stored with guidance to
edit it through the CLI/API. Missing, zero or unsafe saved revisions block edit
submission. Budget edits preserve fields the form does not expose. Custom
calendar resets, minute-based windows and unknown window kinds are shown and
kept as stored while other fields remain editable. Named multi-window budgets
are read-only in this form, with a reason and CLI/API guidance; the legacy form
cannot construct a valid replacement for them. Budget preview snapshots use the
exact serializer, including unmodeled large integers.

These are behavioral safeguards and shared contracts, not a Console layout
overhaul. Unit and local-stack tests do not establish compatibility with every
remote provider, browser version or deployment configuration.
