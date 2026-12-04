# Storage backends and managed database options

AIPlex supports memory, SQLite, PostgreSQL and Firestore through the same registry, resource, quota, usage and audit interfaces. Backend selection changes persistence; it does not change authorization or make an unqualified deployment production-ready.

## Implemented behavior

| Backend | Persistence and transactions | Query behavior | Validation boundary |
| --- | --- | --- | --- |
| `memory` | Process-local state. A restart loses data. Quota mutations are serialized within that process. | In-memory filtering with tenant and record-count bounds. | Used by unit tests and the default local stack. Refused for production QuotaPlex. |
| `sqlite` | Pure-Go SQLite, WAL mode, one database connection per store, a process-local write mutex and a 5-second busy timeout. | Indexed tenant/time queries; some usage and audit filters run in Go. | File reopen, CAS, concurrent admission and ledger contracts are tested against SQLite. No throughput limit has been qualified. |
| `postgres` | The shared SQL adapter uses `pgx`. Quota/resource transactions use `SERIALIZABLE` and retry serialization failures or deadlocks up to five attempts. | The same cursor and post-filter logic as SQLite. Record bodies are JSON in `TEXT` columns. | Placeholder translation is tested. Managed PostgreSQL, failover and concurrent multi-replica operation still need qualification. |
| `firestore` | Native transactions; quota transactions retain the package's bounded record count. | Tenant-scoped ordered scans, with a continuation cursor when the filter scan bound is reached. | Transaction and recovery tests exist for the official emulator. Managed Firestore is not qualified by those tests. |

The SQL adapter creates ordinary tables and indexes. It does **not** install PostgreSQL row-level security, JSONB indexes, SQL analytics rollups, per-tenant schemas or dedicated databases. Tenant isolation is enforced by the application and its store queries. Modern resource, quota, usage and audit records carry tenant keys; legacy registry tables also contain deployment-wide entities. A tenant's `isolation_tier` metadata does not provision a separate database.

## Configuration

| Variable | Values / default | Purpose |
| --- | --- | --- |
| `AIPLEX_STORAGE_BACKEND` | `auto` (default), `memory`, `sqlite`, `postgres`, `firestore` | `auto` chooses PostgreSQL when `AIPLEX_DATABASE_URL` is set, SQLite when `AIPLEX_SQLITE_PATH` is set, Firestore when `GCP_PROJECT` is set, otherwise memory. |
| `AIPLEX_DATABASE_URL` | PostgreSQL DSN | Required for `postgres`. Supply credentials through the deployment's secret mechanism. |
| `AIPLEX_SQLITE_PATH` | Database file path | Required for `sqlite`. `aiplex dev --persist` selects a file under `~/.aiplex/dev/`. |
| `GCP_PROJECT` / `FIRESTORE_DATABASE` | Project ID / `(default)` | Firestore configuration. |
| `AIPLEX_USAGE_RETENTION` | `2160h` (90 days) | Positive duration controlling usage-record visibility and feedback expiry. |

PostgreSQL hosting options include Cloud SQL, AlloyDB, RDS, Aurora, Azure Database for PostgreSQL, Neon and self-hosted PostgreSQL. These are deployment candidates for the shared adapter; the repository has not qualified each service. Connection authentication, TLS, backup/restore, network access and workload capacity remain deployment responsibilities.

Startup fails if an explicitly selected SQL backend cannot connect or migrate. It also fails when QuotaPlex is enabled outside development mode with the memory backend. Schema creation is idempotent and runs in `sqlstore.Open`; it is not a general migration/rollback framework.

## Pagination and retention

SQL usage requests scan at most 10,000 candidate records when filters need inspection of the JSON body. Audit free-text searches scan at most 5,000 candidates. Reaching either bound returns a cursor after the last scanned record, including when the page is empty. Continue until `next_cursor` is absent; an empty page alone does not mean the search is complete. Pages remain ordered by timestamp and ID, so equal timestamps do not skip or duplicate records.

Usage `Get`, `List` and cost backfill exclude records outside the configured retention window. Feedback `Latest` and `History` exclude expired feedback. A backfill accepts only a known, valid cost and never replaces an existing estimated or settled cost.

SQL expiry controls API visibility. Automatic physical deletion of expired SQL usage and feedback rows is **not implemented**. Plan database housekeeping separately if deletion deadlines or disk growth matter. The control-plane audit table has no automatic SQL retention policy either. Firestore TTL deletion is configured separately from read-time expiry checks.

## Work that remains

- Qualify PostgreSQL transactions and recovery against a real server, then against the intended managed service and replica count.
- Add and qualify bounded SQL expiry cleanup, including indexes, crash recovery and operator visibility.
- Measure realistic admission, settlement and filtered-query workloads before publishing capacity guidance.
- Implement database-level isolation only if required by the deployment; a tenant directory entry does not provide it.
- Keep analytics offload and any shared cache/rate-limit tier explicit. The repository has no Redis/Valkey adapter or warehouse CDC pipeline.

## Local verification

```bash
go test -race ./internal/registry/sqlstore -count=1
```

The suite exercises real SQLite transactions, CAS tombstones, restart durability, concurrent quota admission, sparse usage/audit pagination past the scan bounds, expiry, feedback, cost backfill and PostgreSQL placeholder translation. Passing it does not establish PostgreSQL or cloud-service qualification.
