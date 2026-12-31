# Storage backends and managed database options

AIPlex supports memory, SQLite, PostgreSQL and Firestore through the same registry, resource, quota, usage and audit interfaces. Backend selection changes persistence; it does not change authorization or make an unqualified deployment production-ready.

## Implemented behavior

| Backend | Persistence and transactions | Query behavior | Validation boundary |
| --- | --- | --- | --- |
| `memory` | Process-local state. A restart loses data. Quota mutations are serialized within that process. | In-memory filtering with tenant and record-count bounds. | Used by unit tests and the default local stack. Refused for production QuotaPlex. |
| `sqlite` | Pure-Go SQLite, WAL mode, one writing connection per store and up to four read connections for resources, immediate write transactions by default and a 5-second busy timeout. | Indexed usage projections apply every current usage filter before JSON decoding; audit free-text filtering remains bounded in Go. | File reopen, CAS, concurrent admission and ledger contracts are tested against SQLite. No throughput limit has been qualified. |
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

A file database in WAL mode has a second pool of up to four connections with
`query_only` on and a 5-second busy timeout. Only resource reads outside a
transaction use it: get, list and the kind fingerprints. They run while the
writer commits, and they see every write that has committed. Writes,
transactions, quota, replay claims, usage, audit and sessions stay on the
single writing connection. An in-memory database, a `cache=shared` URI and a
database that did not enter WAL mode, and one opened with
`_pragma=locking_mode(EXCLUSIVE)`, keep one connection for everything. Path
options apply to the read connections too, except the busy timeout, journal
mode, auto vacuum and `query_only` settings. Startup fails if the read
connections cannot read the file. SQLite cannot reset a WAL file while a
reader is inside it, so constant reads can delay a checkpoint and let the file
grow. This has not been measured under sustained load.

Callers can cancel while waiting for a pool connection. SQLite's
own lock wait can still consume the native busy timeout. Do not use the WAL
file as shared storage across hosts. For multi-host deployments, use a shared
database and run the [failure drills](operations-resilience.md).

## Pagination and retention

SQL usage requests apply all supported predicates before decoding at most `limit + 1` records. Indexed projections include resource/operation, tags, budgets and caller visibility. Audit free-text searches still scan at most 5,000 candidates and return a continuation at the scan bound, including for empty pages. Audit `List` and `Export` fail closed with `503 AUDIT_UNAVAILABLE` when no audit store is configured or the initial page read fails, and NDJSON export appends a final `{"export_status":"complete"|"truncated"|"error","events":N,...}` trailer line after writing events (`export_status="truncated"` includes `next_cursor` at the 10,000-event cap). Firestore filtered pages can also be empty and resumable. Continue until `next_cursor` is absent; an empty page alone does not mean the search is complete. Pages remain ordered by timestamp and ID, so equal timestamps do not skip or duplicate records. Resource APIs also support opt-in pages; their cursor and compatibility rules are in [persistence contracts](persistence-contracts.md#resource-pagination).

Usage `Get`, `List` and cost backfill exclude records outside the configured retention window. Feedback `Latest` and `History` exclude expired feedback. A backfill accepts only a known, valid cost and never replaces an existing estimated or settled cost.

SQL expiry controls API visibility. Automatic physical deletion of expired SQL usage and feedback rows is **not implemented**. Plan database housekeeping separately if deletion deadlines or disk growth matter. The control-plane audit table has no automatic SQL retention policy either. Firestore TTL deletion is configured separately from read-time expiry checks.

## Moving data

`aiplex db migrate` copies a database. `aiplex export` and `aiplex import` copy the configuration of one tenant through the API.

### Copy a database

Stop every AIPlex process that uses either database, then:

```bash
aiplex db migrate --from ./aiplex.db --to-env AIPLEX_DATABASE_URL --dry-run
aiplex db migrate --from ./aiplex.db --to-env AIPLEX_DATABASE_URL
```

An address is a SQLite file (`./aiplex.db` or `sqlite:///var/lib/aiplex/aiplex.db`) or a PostgreSQL address (`postgres://user@host:5432/aiplex` or `host=db dbname=aiplex`). Any other form is refused. Percent-encode special characters in the password of a URL: one with an unescaped `@` is refused. `--from-env` and `--to-env` read the address from an environment variable, so a password stays out of the process list. The command never prints a password.

**The source is only read.** It has to exist, hold data and be at the schema version of the `aiplex` you run. The command creates nothing for a missing file, with or without `--dry-run`. A database of an older release has to be started once with this release before it can be copied.

**The target is replaced in one transaction.** Before the commit, the command reads the copied tables back and compares every row with the source by count and digest, the derived usage tables included. It then reads the source a second time and stops if anything changed since the copy began. After any failure the target holds what it held before. The one exception is a connection that breaks during the commit: the command says that it does not know the outcome, and `--dry-run` shows what the target holds. A target that holds data is refused unless you pass `--overwrite`, which shows both row counts and asks first (`--yes` answers it in scripts). The source itself is refused as a target, also under another address, and so is a SQLite file of another program. A target of an older release first gets the schema of this release, as if you had started this release on it, and keeps that schema even if the copy fails.

The command does not notice a server that keeps running without writing during the copy. What it writes later stays in the old database, and a server on the target keeps serving the configuration it has in memory. That is why both have to be stopped.

**A dry run changes nothing.** It lists what a copy would read, what it would leave behind, and [text that PostgreSQL cannot store](#text-that-postgresql-cannot-store). It also asks a PostgreSQL target whether the schema of its `search_path` exists, whether it accepts writes, and whether the role may create the missing tables and change the rows of the others. If the copy would be refused, it ends with the same error and exit code. It does not find out whether a SQLite target can be written.

A copy prints a line on stderr before each table. The limits `statement_timeout`, `idle_in_transaction_session_timeout` and `transaction_timeout` of a PostgreSQL server do not end it, on either side. They still apply while the target gets its schema, and the command cannot lift the limits of a proxy or pooler.

Every copy leaves this behind, and the report lists it:

| Left behind | Why |
| --- | --- |
| Sign-ins in progress (`identity-oauth-pending-state`) | The person starts again |
| Expired replay nonces | No longer checked |
| Rate-limit counters (`aiplex_caller_windows`) | They count one minute and restart from zero |
| Open circuit breakers (`aiplex_breaker_states`) | Replicas find outages again |
| [Configuration fingerprints](persistence-contracts.md#configuration-fingerprints) (`module_resource_fingerprints`) | The target writes its own |
| Schema version (`aiplex_schema_versions`) | Each database keeps its own |

The [records](identityplex.md#session-record) of delegated OAuth sessions are copied, but the sessions stay in Secret Manager. If the target uses another Secret Manager project, those users sign in again.

The exit code is 2 for an address, source or target that cannot be used and for text that needs `--escape-text`, 4 for a missing source file, 5 when the target holds data, a database is in use or the source changed, and 1 for anything else.

#### Copy only the configuration

`--scope config` copies every stored resource, including budgets with their overrides and granted top-ups, configuration revisions, and the registry with agents, role bindings, user scopes and delegations. It also copies what was decided about quotas: the active quota policies with their host configuration, the bindings that are [quarantined after an overrun](quotaplex-integration.md#respond-to-an-overrun), and the [allocations of the organization](organization-allocation.md). An API with the quota file of the source starts on the copy.

This stays behind as well, and the target keeps what it has of it:

| Left behind with `--scope config` | What that means for the copy |
| --- | --- |
| Usage records with their feedback, audit events, runs with their events and the actions taken on them, and the histories of deployments, skill calls and policy denials | Reports and the audit log show only what happened on the target |
| Quota counters, attempts and MCP tasks | Every budget and allocation starts its current window at zero, so the copy allows again what was already spent. A [task](mcp-task.md) of the source is not found there. A [batch](model-batches.md#open-state) whose quota attempt is still open never settles there, and the last line of its results is withheld |
| Quota loans | Grant them again with `aiplex quota loan-grant` |
| Schedulers | The first start creates them with empty queues. The API refuses to start if a [`scheduling` entry](quotaplex-integration.md#membership-configuration-and-administration-mechanisms) of the quota file has an `expected_digest`, so leave it out for this start |
| Unexpired replay nonces | A [process proof](process-replay.md) that was just used at the source can be used once more on the copy until it expires |

A target that already has another quota policy or host configuration active keeps its own policies, quarantined bindings and allocations, because its API would not start on those of the source. The report says so. Set its allocations with `aiplex quota organization set`.

#### Text that PostgreSQL cannot store

PostgreSQL stores no text with a zero byte or with bytes that are not UTF-8. SQLite does. AIPlex 2.2.0 and older put the decoded path of every audited request into the audit log, refused requests included, so one `DELETE /api/v1/budgets/a%00b` is enough. This release refuses such a request with `400`.

A copy from SQLite to PostgreSQL first checks the text of every row, and so does its dry run. If there is such text, nothing is copied. The command says how many rows have it and names table, tenant, key and columns of the first 100.

`--escape-text` copies these rows and writes each such byte as `\x` and two hex digits, here `/api/v1/budgets/a\x00b`. The report lists the rows that were changed. The hashes of the audit log were made from the original bytes, and the copy keeps them. `aiplex audit verify` therefore answers `Valid: false` for an export from the copy, and with `-o json` it names exactly the changed events in `broken_links`. Keep the source database as the proof, because only it has the original bytes. An export from the source verifies. Only events with bytes that are not UTF-8 can be named there too, because an export cannot hold these bytes.

### Copy the configuration of a tenant

```bash
aiplex export --out tenant.json
aiplex import -f tenant.json --dry-run
aiplex import -f tenant.json
```

Both commands need the `admin` role. The bundle is JSON or YAML (`-o yaml`) and sorted. It holds references to secrets instead of secret values, and no webhook [whose URL can hold a credential](#webhooks-with-a-credential-in-the-url). Export fails if any section cannot be read. `--skip-unavailable` leaves out sections whose module is switched off. The bundle names every section that is left out.

A section that was exported is in the bundle even when it is empty:

| Section | Holds |
| --- | --- |
| `network_profiles`, `oauth_profiles` | Network and OAuth profiles |
| `model_surfaces`, `tool_connections`, `agent_connections`, `client_destinations` | Saved connections |
| `agent_bindings`, `client_registrations` | Agent bindings and client registrations |
| `access_points` | Access points |
| `budgets` | Budgets, without overrides and top-ups |
| `model_prices`, `contract_discounts`, `licensed_seats` | Prices, discounts and licensed seats |
| `access_policies`, `hook_policies` | Access policies and hook policies |
| `alert_webhooks` | Alert webhooks, without those that have [a credential in the URL](#webhooks-with-a-credential-in-the-url) |
| `role_bindings` | Role bindings. They apply to every tenant, so only an administrator of the [home tenant](authorization.md#tenant-rules) can export and import them |
| `deployment_intents` | Only with `--include-deployment` |

Everything else stays where it is. `aiplex export` writes this list to `skipped_sections` and to stderr, and `aiplex import` prints it:

| Not in a bundle | What to do |
| --- | --- |
| `budget_adjustments` | Overrides, granted top-ups and top-up requests. A grant imported twice would be credited twice. Read them with `aiplex budgets adjustments list <budget-id>`, or copy the database |
| `credentials` | Secret values and people's sign-ins. Create the secrets in the new environment. People sign in again |
| `user_scopes`, `user_identity_providers`, `tenants`, `llm_routes` | They apply to the whole deployment, not to one tenant. Read them with `aiplex agents user-scopes get <principal-id>`, `aiplex identity user-providers list`, `aiplex tenants list` and `aiplex llm routes` |
| `agents` | Agent registrations and identities belong to one deployment. Register them again with `aiplex agents register <client-id> --name <name>` |
| `sharing` | Who may use a connection, skill, shared agent or memory. Imported connections stay private until they are shared again |
| `skills_agents_memory` | Published skills, shared agents, memory, attestations and quarantines. Publish, attest and quarantine again |
| `licensed_rosters` | Rosters synced from a seat source. Sync them again |
| `organization_allocations`, `sandbox_policy`, `fleet` | Read them with `aiplex quota organization get <tenant>`, `aiplex sandboxes policy get` and `aiplex fleet` |
| `price_mapping` | The reviewed SKU mapping of [price sync](price-sync.md#from-the-api-and-console). Read it with `GET /api/v1/billing/price-mapping` and save it with `PUT` in the new deployment |
| `deployments` | Instances, plans, approvals and delegations describe what runs now |
| `records` | Usage, audit events, quota counters, runs and batches. Copy the database |

An export reads one section after another. If someone changes the tenant meanwhile, the bundle can hold the state before and after the change.

`get -o json` and `get -o yaml` of a single resource can be passed to the matching `apply` or `set` command.

#### How an import writes

The import first lists what the tenant holds. Then it writes only what is missing or differs. `--on-conflict` decides about what differs: `fail` (the default) leaves it and ends with an error, `skip` leaves it, and `update` replaces it. If a run ends early, run the same command again: it goes on with what is missing.

`--dry-run` writes nothing. It says what a run would do, and which resources refer to one that is neither in the bundle nor in the tenant. The other checks of the API need a write. For example, a dry run does not notice that a secret, an identity reference or a deployed skill server is missing, or that an endpoint is not allowed. Network profiles, agent connections and agent bindings hold the ID of their tenant, and the API refuses them in a tenant with another ID.

A resource is saved after those that it refers to. An access point can be there before the budgets and policies that limit it, so import into a tenant that does not serve calls yet.

An access point and a client registration can refer to each other. The import then saves the access point twice. At first it has only its models and the principal `nobody: aiplex import has not completed this access point`, which no caller can have, so it admits nobody. After the registration it is completed. If the run ends in between, the next import completes it. An access point that the tenant already holds is never closed like this. If a new registration needs a model that only the new version of such an access point has, the API refuses both. Then add the model to the access point by hand first.

A write is refused if someone else changed the resource since the import listed it. New licensed seats are the exception: they are sent 200 at a time, and a seat that someone else adds at the same moment is replaced.

Every other write is one request, and the API allows a caller [600 requests per minute](high-availability.md#per-caller-rate-limits) unless you set another limit. When the limit is reached, export and import say how long they wait, and then go on.

#### Webhooks with a credential in the URL

Whoever knows the URL of a Slack or PagerDuty webhook can post to it, and the query string of any URL can hold a key. Export leaves out webhooks of the format `slack` or `pagerduty` and those with a query string, and `skipped_sections` names each one. Copy such a webhook by hand, without its revision, which belongs to the old tenant. Here `new` is the CLI context of the new tenant:

```bash
aiplex alerts get ops-slack -o yaml | grep -v '^revision:' > ops-slack.yaml
aiplex --context new alerts apply ops-slack -f ops-slack.yaml
```

This file holds the credential, so delete it afterwards. The URLs of all other webhooks are in the bundle. If one has a key in its path, keep the bundle like a secret.

#### Bundles of older releases

`aiplex import` also reads bundles of 2.2.0 and 2.1.0. They can hold every webhook URL, so keep them like secrets. 2.2.0 exports deployment intents only with `--include-deployment` and does not say so. 2.1.0 left out sections that it did not know or could not read and still reported success. Check the list of missing sections that the import prints.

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
