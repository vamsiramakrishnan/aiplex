# Storage backends and managed database options

AIPlex supports memory, SQLite, PostgreSQL and Firestore through the same registry, resource, quota, usage and audit interfaces. Backend selection changes persistence; it does not change authorization or make an unqualified deployment production-ready.

## Implemented behavior

| Backend | Persistence and transactions | Query behavior | Validation boundary |
| --- | --- | --- | --- |
| `memory` | Process-local state. A restart loses data. Quota mutations are serialized within that process. | In-memory filtering with tenant and record-count bounds. | Used by unit tests and the default local stack. Refused for production QuotaPlex. |
| `sqlite` | Pure-Go SQLite, WAL mode, one connection per store, immediate write transactions by default and a 5-second busy timeout. | Indexed usage projections apply every current usage filter before JSON decoding; audit free-text filtering remains bounded in Go. | File reopen, CAS, concurrent admission and ledger contracts are tested against SQLite. No throughput limit has been qualified. |
| `postgres` | The shared SQL adapter uses `pgx`. Admission, dispatch and settlement of managed calls lock the quota records they change (`READ COMMITTED` with row locks), so calls that share a budget [wait for each other](production-qualification.md#calls-that-share-one-budget) for one commit instead of failing. Resource writes lock the row they change in the same way. Quota administration and the audit log use `SERIALIZABLE` and repeat a failed transaction up to 12 times with a short random wait. PostgreSQL 13 or newer is required. | Indexed usage projections and membership tables; canonical records are JSON in `TEXT` columns. | Local PostgreSQL 17.12 migration, advisory lock, projection and CAS tests run under the race detector. Managed PostgreSQL failover and deployment capacity remain unqualified. |
| `firestore` | Native transactions; quota transactions retain the package's bounded record count. | Tenant-scoped ordered scans, with a continuation cursor when the filter scan bound is reached. | Transaction and recovery tests exist for the official emulator. Managed Firestore is not qualified by those tests. |

The SQL adapter creates ordinary tables, indexes and triggers. The triggers maintain the usage projections and the [configuration fingerprints](persistence-contracts.md#configuration-fingerprints). It does **not** install PostgreSQL row-level security, JSONB indexes, SQL analytics rollups, per-tenant schemas or dedicated databases. Tenant isolation is enforced by the application and its store queries. Modern resource, quota, usage and audit records carry tenant keys; legacy registry tables also contain deployment-wide entities. A tenant's `isolation_tier` metadata does not provision a separate database.

## Configuration

| Variable | Values / default | Purpose |
| --- | --- | --- |
| `AIPLEX_STORAGE_BACKEND` | `auto` (default), `memory`, `sqlite`, `postgres`, `firestore` | `auto` chooses PostgreSQL when `AIPLEX_DATABASE_URL` is set, SQLite when `AIPLEX_SQLITE_PATH` is set, Firestore when `GCP_PROJECT` is set, otherwise memory. |
| `AIPLEX_DATABASE_URL` | PostgreSQL DSN | Required for `postgres`. Supply credentials through the deployment's secret mechanism. |
| `AIPLEX_SQLITE_PATH` | Database file path | Required for `sqlite`. `aiplex dev --persist` selects a file under `~/.aiplex/dev/`. |
| `GCP_PROJECT` / `FIRESTORE_DATABASE` | Project ID / `(default)` | Firestore configuration. |
| `AIPLEX_USAGE_RETENTION` | `2160h` (90 days) | Positive duration controlling usage-record visibility and feedback expiry. |

PostgreSQL hosting options include Cloud SQL, AlloyDB, RDS, Aurora, Azure Database for PostgreSQL, Neon and self-hosted PostgreSQL. These are deployment candidates for the shared adapter; the repository has not qualified each service. Connection authentication, TLS, backup/restore, network access and workload capacity remain deployment responsibilities.

Startup fails if an explicitly selected SQL backend cannot connect or migrate. It also fails when QuotaPlex is enabled outside development mode with the memory backend. Ordered embedded Goose migrations run in `sqlstore.Open` under a PostgreSQL advisory lock or portable SQLite file lock. Existing version-1 installations are preserved by an idempotent baseline; usage projections are backfilled transactionally. The API does not run destructive rollback migrations. See [persistence contracts](persistence-contracts.md).

### SQLite under contention

Independent pools on the same local WAL file reserve the writer before
reading a snapshot. This avoids a stale reader failing with
`SQLITE_BUSY_SNAPSHOT` when promoted to a writer. Read-only transactions
still allow a peer to write. An explicit `_txlock` option keeps its configured
behavior. Use the default for ordinary file paths.

Callers can cancel while waiting for the pool's single connection. SQLite's
own lock wait can still consume the native busy timeout. Do not use the WAL
file as shared storage across hosts. For multi-host deployments, use a shared
database and run the [failure drills](operations-resilience.md).

## Pagination and retention

SQL usage requests apply all supported predicates before decoding at most `limit + 1` records. Indexed projections include resource/operation, tags, budgets and caller visibility. Audit free-text searches still scan at most 5,000 candidates and return a continuation at the scan bound, including for empty pages. Audit `List` and `Export` fail closed with `503 AUDIT_UNAVAILABLE` when no audit store is configured or the initial page read fails, and NDJSON export appends a final `{"export_status":"complete"|"truncated"|"error","events":N,...}` trailer line after writing events (`export_status="truncated"` includes `next_cursor` at the 10,000-event cap). Firestore filtered pages can also be empty and resumable. Continue until `next_cursor` is absent; an empty page alone does not mean the search is complete. Pages remain ordered by timestamp and ID, so equal timestamps do not skip or duplicate records. Resource APIs also support opt-in pages; their cursor and compatibility rules are in [persistence contracts](persistence-contracts.md#resource-pagination).

Usage `Get`, `List` and cost backfill exclude records outside the configured retention window. Feedback `Latest` and `History` exclude expired feedback. A backfill accepts only a known, valid cost and never replaces an existing estimated or settled cost.

SQL expiry controls API visibility. Automatic physical deletion of expired SQL usage and feedback rows is **not implemented**. Plan database housekeeping separately if deletion deadlines or disk growth matter. The control-plane audit table has no automatic SQL retention policy either. Firestore TTL deletion is configured separately from read-time expiry checks.

## Direct SQLite <-> PostgreSQL migration and declarative export/import

AIPlex provides two supported paths for moving between single-replica SQLite and shared PostgreSQL deployments:

1. **Direct database migration (`aiplex db migrate`).** Copies persisted SQLite or PostgreSQL tables inside one target transaction (`--scope all` or `--scope config`), after running Goose migrations on both stores. Use `--from-env` / `--to-env` so database credentials never appear in process arguments; DSN passwords are redacted in reports and errors. Migration excludes ephemeral PKCE pending states (`identity-oauth-pending-state`) and expired replay nonces (`aiplex_nonces`), leaves out the counters of the per-caller rate limit (`aiplex_caller_windows`), preserves resource revisions, deletion tombstones, `configuration_head.generation`, and bit-exact verifiable `audit_events` hash chains, rebuilds `usage_ledger_tags`, `usage_ledger_budgets` and the configuration fingerprints through target triggers, fails closed on non-empty targets unless `--overwrite` is confirmed, and verifies every table (and derived usage projection tables) by row count and collation-independent 256-bit content digest after commit.

   ```bash
   aiplex db migrate --from ./aiplex.db --to-env AIPLEX_DATABASE_URL --dry-run
   aiplex db migrate --from ./aiplex.db --to-env AIPLEX_DATABASE_URL --scope all
   ```

2. **Declarative tenant backup/restore (`aiplex export` / `aiplex import`).** `aiplex export` paginates all declarative tenant configuration resources into a deterministic, zero-secret `aiplex.export/v2` JSON or YAML bundle and fails closed on any API error (pass `--skip-unavailable` only when intentionally skipping disabled optional modules). `aiplex import -f <bundle>` restores resources in topological dependency order (`network-profile` / `oauth-profile` -> surfaces / connections / clients -> `access-point` -> budgets / prices / discounts / seats -> policies / hooks / webhooks / role bindings) with `--dry-run`, idempotent unchanged detection, and `--on-conflict fail|skip|update`. Individual `get -o json|yaml` outputs (including wrapped `spec`, `policy`, and `price` envelopes) also roundtrip directly into `apply`/`set` commands.

## Work that remains

- Extend local PostgreSQL qualification to the intended managed service, failover mode, workload and replica count.
- Add and qualify bounded SQL expiry cleanup, including indexes, crash recovery and operator visibility.
- Measure realistic admission, settlement and filtered-query workloads before publishing capacity guidance.
- Implement database-level isolation only if required by the deployment; a tenant directory entry does not provide it.
- Keep analytics offload and any shared cache/rate-limit tier explicit. The repository has no Redis/Valkey adapter or warehouse CDC pipeline (with `AIPLEX_RATE_LIMIT_BACKEND=store` the [per-caller rate limits](high-availability.md#per-caller-rate-limits) are counted in the SQL store).

## Local verification

```bash
go test -race ./internal/registry/sqlstore -count=1
```

The suite exercises real SQLite transactions, CAS tombstones, restart durability, concurrent quota admission, indexed sparse usage filtering, bounded audit pagination, expiry, feedback, cost backfill, SQLite-to-SQLite store migration (including tombstone/audit-chain preservation and PKCE exclusion), the shared per-caller rate limit across three stores on one database, and PostgreSQL placeholder translation. PostgreSQL integration tests additionally require `AIPLEX_TEST_POSTGRES_DSN`; without it they are explicitly skipped. Live SQLite-to-PostgreSQL migration against managed Cloud SQL / AlloyDB has not been run from this local test suite. See [persistence qualification](persistence-contracts.md#generated-sql-and-validation) for the commands and measured query fixture. No local suite establishes cloud-service qualification.
