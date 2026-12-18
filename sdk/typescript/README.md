# @aiplex/sdk (TypeScript)

A typed TypeScript client for the AIPlex HTTP API. It mirrors the Go SDK in `sdk/aiplex/` for the operations listed below, uses global `fetch`, and targets Node 20 or newer as ESM. Runtime dependencies are pinned `lossless-json` and `eventsource-parser`; they also supply the shared Console transport and SSE framing primitives.

The [control-plane contract guide](../../docs/control-plane-contract.md) describes
the generated wire subset, regeneration checks, replacement safety and exact
integer boundaries. The browser-safe exports are `@aiplex/sdk/wire`,
`@aiplex/sdk/transport` and `@aiplex/sdk/sse`.

This package is **not published to npm**. Install it from the repository path. Its tests have only been run against the local development stack (`aiplex dev`) and the local fake server used by the unit tests.

## Install

Build the package once, then install it from the repository path:

```bash
cd sdk/typescript && npm ci && npm run build   # produces dist/
npm install /path/to/repo/sdk/typescript        # in your own project
```

## Example

```ts
import { AiplexClient, type UsageFilter } from "@aiplex/sdk";

// Reads AIPLEX_URL and AIPLEX_TOKEN when the options are omitted.
const client = new AiplexClient({ baseUrl: "http://127.0.0.1:19190", token: "<token>" });

const who = await client.whoami();
console.log(who.identity?.principalId);

const filter: UsageFilter = { accessPointId: "local" };
for await (const record of client.iterUsageRecords(filter, { limit: 100 })) {
  // Unknown counters and costs are null, never 0. Money is a string.
  console.log(record.id, record.modelId, record.status, record.cost?.amountDecimal ?? null);
}

const summary = await client.usageSummary(undefined, { groupBy: ["model_id"] });
console.log(summary.recordsScanned, summary.truncated);
```

Errors throw `AiplexError` with `statusCode`, `code`, `message`, `details`, `requestId` and `traceId`. The token is never included in an error message, `String(client)` or `JSON.stringify(client)`.

The client does not follow redirects: every request is sent with `redirect: "manual"`. Node's `fetch` follows redirects by default; Node 22 drops `Authorization` when the target is another origin (another host or port) but still sends the request there (a 307 or 308 repeats the method and body), and other runtimes differ. The API never redirects, so a 301, 302, 303, 307 or 308 answer (or a browser's opaque redirect) is a wrong `AIPLEX_URL` or a proxy that rewrites requests; it throws `AiplexError` with code `redirect_refused`, the status (`null` for an opaque redirect), and only the scheme and host of the `Location` (never its path or query). A 304 is not a redirect and throws the usual `unknown` error. A `fetch` you pass in is called as given, with `redirect: "manual"` in its init; if it ignores that and follows redirects, its redirect policy is yours, and the SDK cannot tell.

## Request boundaries and pagination

Resource IDs must name one path segment. The client rejects dot segments, slashes,
backslashes, NUL or newline characters, surrounding whitespace and invalid or
excessively nested percent encoding before sending a request. IDs are limited to
512 UTF-8 bytes, matching the Go client. Subject identities that contain `/`
(such as a SPIFFE ID) use the overview endpoint's `id` query parameter instead.

Pagination iterators follow `next_cursor` even when a page contains no records.
They stop with `pagination_stalled` if the server returns any previously visited
cursor, including a cycle across multiple pages. The client does not silently
retry or restart the query.

`listAccessPointsPage(limit, cursor)` and `listBudgetsPage(limit, cursor)` opt into
bounded resource pages without changing legacy List return types. Admitted
nonoperators use `listVisibleAccessPoints()` or `listVisibleAccessPointsPage()`
for reduced access-point views; `listAccessPoints()` and `listAccessPointsPage()`
throw an `AiplexError` naming them when the API answers with caller views. `listCapabilities()` exposes explicit availability;
it does not grant permission. `client.withSignal(signal)` binds caller cancellation
to requests and response decoding; `timeoutMs` remains a separate request bound.

Known typed integer fields retain the public `number` API and reject unsafe
integers. Unknown specification extensions retain large integers as `bigint`;
use the exported `stringifyJSON` rather than native `JSON.stringify` when
serializing those raw values. Money remains an exact string. Access-point
roundtrips preserve current admission, trust, attribution, routing and telemetry
fields and nested extensions; explicitly edited fields win over the old raw copy.

## Covered operations

- `whoami()`
- Access points: `listAccessPoints()`, `getAccessPoint(id)`, `putAccessPoint(spec, revision)` (revision 0 creates), `deleteAccessPoint(id, revision)`, `connectAccessPoint(id, client?)`
- Budgets: `listBudgets()`, `getBudget(id)`, `putBudget(spec, revision)` (revision 0 creates), `deleteBudget(id, revision)`, `previewBudget({subject, accessPoint?, plane?, draft?})` (dry run, changes nothing), `getBudgetStatus(id)` (counters in the current window; operators and members). Definitions, writes and previews are for operators and administrators; budgets need the QuotaPlex module, otherwise a write fails with 409 `QUOTAPLEX_REQUIRED`.
- Usage: `listUsageRecords(filter, options)`, `iterUsageRecords(filter, options)`, `getUsageRecord(id)`, `addUsageFeedback(recordId, {score, label?, comment?})`, `listUsageFeedback(recordId)` (newest first), `getUsageConfig()` (trace link template, feedback and comment switches, allowed tag keys), `usageSummary(filter, options)`, `listPrices()`, `getPrice(id)`, `putPrice(price, revision)` (fields `ModelPrice` does not model, such as `provider`, `effective_from`, `batch` and `source`, are written back from the price you read), `deletePrice(id, revision)`
- Model surfaces: `listModelSurfaces()`, `getModelSurface(id)`, `putModelSurface(id, spec, revision)`, `deleteModelSurface(id, revision)`, `getModelSurfaceCapacity(id)` (last provider limit observation on the replica that answered, and the capacity policy state; advisory, administrators only)
- Tool connections: `listToolConnections()`, `getToolConnection(id)`, `putToolConnection(id, spec, revision)`, `deleteToolConnection(id, revision)`
- Hook policies: `listHookPolicies()`, `getHookPolicy(id)`, `putHookPolicy(policy, revision)`, `deleteHookPolicy(id, revision)`, `testHookPolicy(id, {texts, phase?, plane?})` (dry run; the sample is not stored)

Writes take the revision you read (0 creates) and send it as `If-Match`; a stale revision throws `AiplexError` with code `REVISION_CONFLICT` (status 409 for access points and budgets, 412 for configuration objects) and `isRevisionConflict` true; other 409 refusals such as `QUOTAPLEX_REQUIRED` are not revision conflicts. A write without a revision has `isRevisionRequired` true. `retryAfterMs` carries `Retry-After` (or `null`). The standalone `isRevisionConflict(error)` and `isRevisionRequired(error)` accept the transport's `HTTPError` too. See [refusals in every client](../../docs/control-plane-contract.md#refusals-in-every-client). Deletes need a positive revision. The specifications you write (`BudgetSpec`, `ModelSurfaceSpec`, `ToolConnectionSpec`, `HookPolicySpec`) use the stored JSON field names (snake_case), so reading a record's `spec`, changing it and writing it back keeps every field, including ones this SDK version does not know. Credentials in them are references (`secret_ref`, `auth_secret_ref`, `identity_ref`), never values. An absent optional number in a result (a limit window's `remaining`, a policy's `headroomFraction`) is `undefined`, never `0`. The SDK does not validate these specifications beyond their required fields; the server does.
- Overview: `listOverviewAccessPoints()` / `iterOverviewAccessPoints()`, `getOverviewAccessPoint(id)`, `listOverviewSubjects(kind)` / `iterOverviewSubjects(kind)`, `getOverviewSubject(kind, id)`

## Reserve sandbox capacity

Read `getSandboxPolicy()` before proposing work. If `max_storage_mib` is
set, include a positive `storage_mib` in `admitSandbox()` and
`reserveSandbox()`. Use `parent_id` with `parent_generation` for delegated
work. Preserve the returned generation as a `number` or `bigint`. Pass the
child's generation on its own lifecycle calls. See the
[SandboxPlex guide](../../docs/sandboxplex.md) for settlement and recovery.

## Not covered

- Model and tool calls themselves (chat completions, MCP, A2A). Point an OpenAI or Anthropic SDK at the access point URL instead.
- Usage record ingestion, quota administration and QuotaPlex plans, agent and client registrations, identity providers, skills, runs, dashboards, deployment plans, model routes and providers, model batches, tool connection auth catalogs and tool rule dry runs, the model operation catalog, catalog, instances, and the Go SDK's other administrative resources.
- Budget writes could not be run against `aiplex dev` (it does not enable QuotaPlex); they are covered by the unit tests against a canned server only. Model surface, tool connection and hook policy writes, the capacity read, usage configuration and feedback listing were run against `aiplex dev`.
- Automatic retries and high-level streaming subscriptions. The shared SSE framing primitive is exported separately; application hooks own reconnection and event interpretation.
- Typed models cover the documented fields. Every model keeps the full JSON in `raw`, so newer server fields are available there.

## Tests

The SDK builds and type-checks with TypeScript 7. The private `scripts`
workspace uses TypeScript 5 because `openapi-typescript` needs its compiler
API. A single `npm ci` in `sdk/typescript` installs both from the shared lockfile.
Run `npm run check:contract` there to detect drift in the generated types.

From the repository root:

```bash
make sdk-test
```

Or in `sdk/typescript`: `npm ci && npm test`. `test/integration.test.ts` runs only when `AIPLEX_URL` and `AIPLEX_TOKEN` are both set, and is skipped otherwise.
