# Persistence contracts and schema upgrades

The persistence boundary separates revisioned resources, dependency-fenced
configuration, multi-record quota accounting, and append-only usage/audit data.
These have different atomicity requirements. They share bounded primitives and
backend qualification tests without becoming one unconditional CRUD interface.

## Ordered SQL migrations

`sqlstore.Open` applies embedded, ordered migrations with
[Goose Provider](https://pressly.github.io/goose/documentation/provider/) v3.30.2.
This version builds with the repository's Go 1.26.12 minimum. Application binaries
contain the migration files; startup does not download a migration tool.

The migration history is `aiplex_schema_versions`. Version 1 is an idempotent
baseline of the existing schema. Existing installations with the earlier
`schema_migrations` version-1 stamp keep that table and their data. No record,
configuration generation or resource tombstone is reset. Version 2 adds and
backfills usage query projections. Version 6 adds `aiplex_caller_windows`, the
counters of the shared [per-caller rate limit](high-availability.md#per-caller-rate-limits),
and drops `aiplex_rate_limits`, which 2.2.0 created outside the migrations. On
PostgreSQL the table is `UNLOGGED` if the service allows that: it is then not
replicated and is empty after a crash or failover, which only opens new windows.
Version 7 adds [configuration fingerprints](#configuration-fingerprints).
Version 8 drops an index of `quota_records` that repeats its primary key and, on
PostgreSQL, replaces two indexes of `module_resources` with one that serves lists
only. Its PostgreSQL statements run outside a transaction, because the other
replicas use both tables meanwhile. Each can be repeated, so a replica that is
stopped in between continues at its next start.
A failed transactional migration does not
record a successful version and can be retried after the underlying issue is
resolved. Applied migrations are immutable; changes use a new numbered file.

Version 9 adds `aiplex_breaker_states`, the open deadlines of the
[shared circuit breakers](reliability-and-routing.md#shared-circuit-breakers)
(only with `AIPLEX_BREAKER_BACKEND=store`). It is a logged table, and a copy
leaves it behind.

An older release starts on a schema that is ahead of it and leaves the newer
versions alone, so replicas of two releases can share a database and a rollback
needs no schema change. A database that has a higher version but lacks a lower
one is refused, so new files are merged in the order of their numbers.

PostgreSQL migrations hold a session advisory lock for the complete sequence.
Replicas that start together take turns: each asks for the lock once a second, for at
most five minutes. SQLite startup holds an exclusive portable file lock on the
resolved database filename plus `.migration.lock`; named in-memory databases are
serialized within the process. The lock is acquired before the first driver connection, including
ping and connection-string PRAGMAs, and remains held through migration completion.
Plain paths and local `file:` URIs resolve their lock identity without opening the
database. Repeated URI `mode` parameters, NULs and dangling final symlinks are
refused when they would make that identity ambiguous. Lock waits respect context
cancellation. The SQLite lock file remains
on disk after release so concurrent processes never lock different inodes. Unix
and Windows use [gofrs/flock](https://pkg.go.dev/github.com/gofrs/flock)'s platform implementation. Use a local
filesystem that supports SQLite WAL and operating-system file locks.

A previous process can still briefly hold SQLite's own exclusive lock while
closing its last WAL connection. Startup installs a short native busy wait before
its first connectivity read and retries only that read on typed `SQLITE_BUSY`,
within the existing five-second contention budget and caller context. Cancellation
and deadlines stop that wait; connection setup errors, writes, and migrations are
not replayed. After the read succeeds, the normal five-second runtime busy timeout
is restored. Deterministic tests hold the database lock through startup and check
success, cancellation, deadline handling, and subsequent reopen.

The first projection backfill reads existing usage records and builds indexes
inside a transaction. Allow startup time and disk headroom proportional to the
ledger size. Back up the database before upgrading. The application exposes
forward migrations only; it does not automatically run destructive down
migrations or promise rollback after future schema contractions.

## Usage projections

Canonical usage records remain JSON in `record_json`. Scalar projection columns
cover resource, operation, digest, skill, parent request, usage bound, hook
decision and batch status. Membership tables cover tags and budget IDs. The SQL
query also applies caller visibility through principal and actor columns.

Database triggers maintain projections in the same transaction as canonical JSON
inserts or replacements. This also covers the previous release's insert shape
during a rolling upgrade. Existing records are backfilled through the same
projection path. Removed tags and budget memberships cannot remain as stale
query matches. Tenant keys are part of every projection lookup.

All current usage filters run in SQL before JSON decoding. A page decodes at
most its requested limit plus one lookahead record. This does **not** mean the
database examines only that many index entries; query-plan efficiency depends on
the selected predicate and workload. The `scanned` response field counts
adapter-examined records, not a total result count or database storage-engine
reads. Audit free-text filtering still uses its separately bounded scan.

### Recorded local benchmark

`BenchmarkUsageSparseResourceQuery` seeds 10,000 SQLite records, with 20 matches
for a resource, operation and caller-visibility filter. It compares the previous
decode-and-filter mechanism with the indexed query on the same in-memory database.
Five measured iterations on an AMD EPYC 9V74 runner produced:

| Mechanism | Time per query | JSON records decoded | Allocated bytes per query |
| --- | ---: | ---: | ---: |
| Legacy post-filter | 64.42 ms | 10,000 | 26,720,680 |
| Indexed projection | 0.423 ms | 20 | 153,419 |

This fixture measured roughly 152 times lower latency and 500 times fewer JSON
decodes. It is not a throughput claim for AIPlex, PostgreSQL, networked storage or
quota admission. These five iterations are one local run, not a latency
distribution or confidence interval; cache state, storage and contention will
change the timing. Reproduce it with:

```bash
go test ./internal/registry/sqlstore -run '^$' \
  -bench '^BenchmarkUsageSparseResourceQuery$' -benchtime=5x -count=1
```

## Resource pagination

`resources.PagedStore.ListPage` is an additive capability implemented by memory,
SQLite, PostgreSQL and Firestore. `resources.Store.List` keeps its complete-slice
contract for existing callers. `resources.ListPage` also supports external legacy
stores through a compatibility fallback that materializes their `List` result;
that fallback cannot promise bounded backend work.

Pages use logical ID order. Cursors are opaque to callers and bound to tenant and
resource kind. The tenant still comes from verified identity. SQLite/PostgreSQL
use indexed seeks. PostgreSQL resource ordering explicitly uses the `C` collation
to match bytewise logical-ID order across backends. Firestore scans a bounded page
and skips tombstones; an empty page with a continuation is valid. Apply the
`module_resources_by_namespace_id` composite index from
`deploy/terraform/firestore.tf` before enabling Firestore paged reads. Creating and
deleting a memory namespace read pages too.

The generic resource endpoints, access-point list and budget list opt into a page
envelope when `limit` or `cursor` is present:

```json
{"records": [], "next_cursor": "opaque continuation", "scanned": 100}
```

`limit` is 1–1000; cursor-only requests use 100. Repeated or malformed parameters,
bad URL encoding and cursors from another namespace are rejected. Without either
paging key the response remains the legacy array. `next_cursor` is omitted on the
last page. Existing roles, visibility and tenant checks still apply.

Non-operator access-point pages contain `AccessPointCallerView`, not the saved
resource definition. Their continuations name only visible, returned access
points, and they omit scan counts. This avoids disclosing denied resource names
or cardinality through cursors. If a bounded visibility scan cannot produce a
safe continuation, the API returns `503 ACCESS_POINT_PAGE_UNAVAILABLE` rather
than claiming that the list is complete.

## Shared traversal and mutation primitives

`pkg/pagination.Walk` continues through empty filtered pages, checks cancellation,
rejects repeated cursor cycles and requires explicit page, record and scan
budgets. Reaching a budget returns an incomplete result and continuation; it does
not turn missing data into a successful empty total. Scan work can exceed its
budget by at most the final bounded backend page, whose cost is known after the
fetch returns.

Usage summaries and managed/report correlation use that walker. Each pass admits
at most 200,000 matching records, 250,000 examined records and 1,024 pages.
`truncated` includes incomplete correlation as well as the primary scan and group
bound. `records_examined` and `pages_read` include both passes;
`scan_limit_reason` identifies the exhausted budget (prefixed with `correlation_`
when that pass caused the limit). Unknown usage and cost remain unknown.

`resources.Precondition` names create-only and exact-revision writes.
`GenerationFence` separately protects configuration dependency reads; its explicit
bootstrap constructor retains the existing operator bootstrap behavior. Both
resource and configuration HTTP handlers share strong-revision parsing and reject
weak, wildcard, list, duplicate, noncanonical and out-of-range tags. Existing
route-specific status/error codes remain compatible. Resource and configuration
storage retain their numeric revision wire formats.

Configuration normalization is shared by adapters: bounded object validation,
payload/key identity agreement, revision stamping and agent credential stripping
have one implementation. SQL reads retrieve the payload and revision in one
snapshot. The roles, the caller's own grants and the configuration generation also
come from one snapshot, so a change that touches several of them is never seen in
part. Transaction retries reset externally returned candidates. Quota's
multi-record transaction and uncertainty/evidence rules remain domain-owned.

## Configuration fingerprints

A change of configuration that one replica has committed applies to the next
request on every replica, with one exception in the table below. The API keeps the
decoded configuration in memory, and checks once per request whether it is still
current. That check must not cost more the more configuration there is.

`module_resource_fingerprints` therefore holds one opaque value per tenant and
kind. Triggers on `module_resources` replace it in the transaction of every write,
whichever release or command writes. A replica reads the values of the tenant in
one short query, and reads the records of a kind again only when its value changed.

| Configuration | How a replica notices a change |
| --- | --- |
| `access-point`, `access-policy`, `agent-connection`, `client-registration`, `hook-policy`, `model-price`, `model-surface` and `tool-connection` on PostgreSQL and SQLite | By the fingerprint of the kind. |
| `budget`, `budget-adjustment` (overrides and top-ups) and `contract-discount` | It reads the records again when its copy is older than five seconds. A change made on the same replica applies at once. If the budgets cannot be read again, the copy stays in use for 30 seconds more; then calls that could draw from a budget are refused. What a budget has left is never read from this copy. |
| Other kinds | It reads the records when it needs them. |
| The kinds with a fingerprint, on Firestore | It reads the records on every request. |
| The kinds with a fingerprint, in memory | The process counts its own writes. |

- Writers of one kind and tenant wait for each other's commit, because they replace
  the same value. Kinds that calls or connectors write therefore have none.
- `TRUNCATE`, disabled triggers and changing the `tenant_id` or `kind` of a row by
  hand are not seen. AIPlex does none of these. If you do, restart the replicas.
- `aiplex db migrate` does not copy the table; the triggers of the target write it.
  So do `pg_restore` and any other way to load the rows.
- To add a kind, write a migration that extends the triggers and inserts a value for
  existing rows, and add it to `fingerprintedKinds`. A test compares both lists. A
  kind that `cachedKind` reads but that is not in the list is read from the store
  every time: slower, never stale.

## Resource writes on PostgreSQL

A resource write locks the row it changes, checks the revision and writes the next
one, at `READ COMMITTED`. Writers of one resource wait for each other, at most three
seconds, and the second one gets the revision conflict it would get if it came later.
A write decides only on the row it changes. A rule that spans several rows needs a
lock that covers them.

## Generated SQL and validation

The initial sqlc v1.31.1 pilot covers resource lookup and paged resource listing.
SQLite and PostgreSQL have separate checked SQL files and generated packages;
normal application builds use committed generated Go and require no generator.
sqlc's [official support table](https://docs.sqlc.dev/en/latest/reference/language-support.html)
classifies Go/PostgreSQL as stable and Go/SQLite as
beta, so both outputs are executed against their databases rather than assuming
generation proves runtime correctness.

```bash
# With sqlc v1.31.1 on PATH:
go generate ./internal/registry/sqlstore
bash tools/check-sql-generated.sh

go test -race ./pkg/pagination ./pkg/resources ./pkg/usageledger \
  ./internal/registry ./internal/registry/sqlstore ./internal/api

# A disposable local PostgreSQL database; tests create isolated schemas:
AIPLEX_TEST_POSTGRES_DSN='postgres://user:password@127.0.0.1:5432/test?sslmode=disable' \
  go test -race ./internal/registry/sqlstore -count=1 -v
```

Local qualification has executed SQLite migrations/CAS/queries and PostgreSQL
17.12 concurrent migration, advisory-lock cancellation, legacy upgrade and query
projection tests. Firestore paging has a real SDK wire test and an opt-in official
emulator test. These checks do not qualify managed-cloud failover, live provider
services or production capacity.

CI checks SQL generation drift, PostgreSQL 17 contracts, the existing SQLite
suite, Firestore emulator paging, and the shared SDK/API contracts. PostgreSQL
SQLSTATE and SQLite extended result codes are matched through typed driver errors;
formatted error text is not treated as proof of a retry or uniqueness conflict.
