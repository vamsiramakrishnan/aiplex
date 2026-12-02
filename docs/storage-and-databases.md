# Storage backends and managed database options

AIPlex separates its persistence contract into clean interfaces (`registry.Store`, `resources.Store`, `quotaplex.Store`, `usageledger.Store`, `usageledger.FeedbackStore`, and `audit.Store`). This guide documents the database investigation behind AIPlex's pluggable SQL backend, compares managed database options for single- and multi-tenant deployments, and explains how to configure each backend.

## Why storage architecture matters for AIPlex

Four distinct workload profiles run inside AIPlex:

1. **Control-plane configuration (`resources.Store`, `tenants`, `role_bindings`, `agents`):** Low write volume, high read fan-out, requires optimistic concurrency (`ETag`/`If-Match`) and revision tombstones so deleted IDs cannot silently reuse old ETags.
2. **QuotaPlex admission & settlement (`quotaplex.Store`):** Latency-sensitive, concurrent multi-record **ACID serializable transactions** (admission hold -> single-claim dispatch fence -> exact settlement or release across multi-interval rolling/calendar windows). Must never overshoot budgets across multiple API replicas.
3. **Usage ledger & control-plane audit trail (`usageledger.Store`, `audit.Store`):** High-append, time-ordered, multi-tenant records queried by time range, principal, model, access point, status, tags, and correlation IDs (`trace_id`, `request_id`), with retention TTL and cost backfill updates.
4. **Ephemeral hot-path state (rate limits, response cache, circuit breakers, directory caches):** Sub-millisecond shared state across replicas (currently per-process in memory; optional Redis/Valkey tier for large multi-replica clusters).

## Do we need managed database options? Investigation findings

**Yes — specifically standard PostgreSQL (compatible with every managed cloud Postgres offering) plus embedded SQLite for zero-ops local/single-node durability.**

Before adding the pluggable SQL backend, AIPlex supported only **In-Memory** (ephemeral) and **Google Cloud Firestore**. Auditing Firestore against production single- and multi-tenant workloads surfaced five structural limits:

1. **Hard cloud lock-in:** Teams on AWS, Azure, on-premises Kubernetes, bare-metal VMs, or local laptops could not run AIPlex durably without GCP Firestore (even though Terraform already provisioned AlloyDB PostgreSQL alongside AIPlex for Ory Hydra/Kratos).
2. **QuotaPlex transaction caps:** Firestore limits transactions to 500 documents / 10 MiB and ~1 write/second per contended document, forcing domain caps (`MaxTransactionRecords = 448`) and creating contention on hot shared tenant/org budgets.
3. **Global write hotspot on legacy configuration:** `configuration_revisions/head` serialized all legacy writes (`agents`, `routes`, `role_bindings`, `user_scopes`) onto one document.
4. **Usage ledger & multi-tenant analytics limits:** Firestore lacks arbitrary multi-column ad-hoc filtering and SQL `GROUP BY` rollups without composite-index explosion (`deploy/terraform/firestore.tf` already requires 15+ manual composite indexes), forcing client-side filtering capped at 5,000 scanned documents per page.
5. **Ephemeral `aiplex dev`:** Restarting `aiplex dev` wiped every access point, budget, surface, and usage record.

## Managed database matrix

| Option | Best for | Multi-replica QuotaPlex ACID | Usage & Audit Queries | Cloud Portability | Operational Effort | AIPlex Status |
| --- | --- | --- | --- | --- | --- | --- |
| **In-Memory (`memory`)** | Unit tests, ephemeral CI, throwaway demos | Single process only | In-memory scan | Anywhere | Zero | **Supported** |
| **SQLite WAL (`sqlite`, pure Go)** | Durable `aiplex dev`, single-node VM / edge / small teams (up to ~100 RPS) | Single-node `BEGIN IMMEDIATE` serializable | Real SQL indexes, zero scan ceiling | Anywhere (single file, zero CGO) | Zero (embedded) | **Supported** |
| **PostgreSQL 16+ (`postgres`) — Cloud SQL, AlloyDB, AWS RDS/Aurora, Azure Flexible Server, Neon, Self-hosted** | **Recommended production default** for single- and multi-tenant enterprise clusters | Native `SERIALIZABLE` / row-level locking across replicas (with retry on SQLSTATE `40001`), no 500-doc cap | Native composite & JSONB indexes, cursor pagination, fast SQL rollups, optional Row-Level Security (RLS) | **100% cloud-neutral** (GCP, AWS, Azure, on-prem) | **Low** when using a managed Postgres service | **Supported** |
| **Google Cloud Firestore (`firestore`)** | GCP-native serverless teams already standardized on Firestore | Optimistic transactions (<=448 docs/tx, ~1 wps hot-doc limit) | Requires composite indexes; 5,000-doc client filter bound on usage ledger | GCP only | Zero (serverless) | **Supported** |
| **OLAP Offload (BigQuery / ClickHouse / OTel Collector)** | 100M+ ledger events/month, long-term BI & chargeback | Not for OLTP admission | Columnar sub-second multi-year analytics | Cloud-neutral (via OTel/CDC) | Managed / medium | **Recommended via OTel export + NDJSON audit export** |
| **Redis / Valkey (Future shared hot-path tier)** | 10+ replica clusters needing shared caller RPM limits, response cache, circuit breakers | Not a durable ledger | Ephemeral KV only | Cloud-neutral (Memorystore, ElastiCache, self-hosted) | Managed / low | **Evaluated (future opt-in adapter)** |

### Recommended managed database architecture by scale

1. **Local dev & single-node evaluation:** `AIPLEX_STORAGE_BACKEND=sqlite` (`aiplex dev --persist`). Zero external containers, full durability across restarts, zero CGO (`modernc.org/sqlite`).
2. **Production single- or multi-tenant (recommended):** Managed **PostgreSQL 16+**:
   - **GCP:** **Cloud SQL for PostgreSQL** (cost-effective default) or **AlloyDB for PostgreSQL** (reuse the existing `deploy/terraform/alloydb.tf` cluster with a dedicated `aiplex` database alongside Ory!).
   - **AWS:** **Amazon RDS / Aurora PostgreSQL** (Serverless v2 or Multi-AZ).
   - **Azure:** **Azure Database for PostgreSQL Flexible Server**.
   - **Self-hosted / air-gapped:** CloudNativePG operator on Kubernetes or standard PostgreSQL 16.
   - **Multi-tenant isolation:** Every row carries `tenant_id` in its primary/composite key. Organizations needing stronger isolation can pair managed Postgres with per-tenant schemas or dedicated databases for regulated enterprise tenants, while AIPlex's tenant directory tracks each tenant's `isolation_tier` (`shared`, `dedicated-schema`, `dedicated-db`).
3. **High-volume analytics (10M–1B+ requests/month):** Keep PostgreSQL focused on operational state (control plane, QuotaPlex, 30–90 days of hot ledger/audit) and stream OpenTelemetry traces/metrics/logs + NDJSON audit exports to your observability/warehouse tier (ClickHouse, BigQuery, Grafana Mimir/Tempo/Loki, Datadog).

## Configuration

Storage selection is controlled explicitly by environment variables (read in `internal/config/config.go` and `cmd/aiplex-api/server.go`):

| Variable | Values / Default | Purpose |
| --- | --- | --- |
| `AIPLEX_STORAGE_BACKEND` | `auto` (default), `memory`, `sqlite`, `postgres`, `firestore` | Explicit backend selection. `auto` selects `postgres` when `AIPLEX_DATABASE_URL` is set, `sqlite` when `AIPLEX_SQLITE_PATH` is set, `firestore` when `GCP_PROJECT` is set, else `memory`. |
| `AIPLEX_DATABASE_URL` | PostgreSQL DSN (e.g. `postgres://user:pass@host:5432/aiplex?sslmode=require`) | Required when `AIPLEX_STORAGE_BACKEND=postgres`. Compatible with Cloud SQL Auth Proxy, AlloyDB Auth Proxy, RDS/Aurora, Azure PG, and Neon. Never logged. |
| `AIPLEX_SQLITE_PATH` | File path (e.g. `/var/lib/aiplex/aiplex.db` or `~/.aiplex/dev/aiplex.db`) | SQLite database file path when `AIPLEX_STORAGE_BACKEND=sqlite`. WAL mode and `busy_timeout=5000ms` are enabled automatically. |
| `GCP_PROJECT` / `FIRESTORE_DATABASE` | GCP project ID / `(default)` | Used when `AIPLEX_STORAGE_BACKEND=firestore` (or `auto` with no SQL config). |

### Fail-closed startup rules

- If `AIPLEX_STORAGE_BACKEND=postgres` and `AIPLEX_DATABASE_URL` is empty or unreachable, `aiplex-api` refuses to start.
- If `AIPLEX_STORAGE_BACKEND=sqlite` and `AIPLEX_SQLITE_PATH` cannot be opened/migrated, `aiplex-api` refuses to start.
- If `quotaplex` is enabled outside development mode (`AIPLEX_DEV_MODE=false`) and the backend is `memory`, `aiplex-api` refuses to start. Durable backends (`postgres`, `sqlite`, `firestore`) satisfy QuotaPlex's durability requirement.
- Database schema migrations run automatically and idempotently on startup via `sqlstore.Open` (`schema_migrations` table).

## Validation status

- **Tested hermetically:** Full SQL backend (`internal/registry/sqlstore`) verified against real pure-Go SQLite (`modernc.org/sqlite`) under `go test -race`: `resources.Store` CAS revisions and deletion tombstones, concurrent `quotaplex.Store` ACID admission/settlement with zero budget overshoot, `usageledger.Store` filtered queries, pagination and cost backfill, `FeedbackStore`, persistent `audit.Store`, and Postgres SQL dialect/placeholder translation.
- **Not yet run against live cloud databases:** Live Google Cloud SQL, AlloyDB, AWS Aurora PostgreSQL, and Azure Database for PostgreSQL instances were not provisioned or load-tested in CI.
