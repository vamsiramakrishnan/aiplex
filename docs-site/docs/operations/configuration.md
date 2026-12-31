---
title: Configuration
description: Environment variables read by the AIPlex API, and the CLI contexts that point at it.
---

# Configuration

The API reads its configuration from environment variables when it starts (`internal/config/config.go`). This page has a row for every setting defined there; a test compares the names and defaults with the code. Settings that belong to one feature and are read elsewhere are in that feature's guide. In a cluster, Helm sets them; locally, export them as in [Local stack with Docker](../getting-started/docker-stack.md), or use [`aiplex dev`](../getting-started/local-development.mdx), which sets them for you.

## Server

| Variable | Default | Meaning |
| --- | --- | --- |
| `PORT` | `8080` | Listener port |
| `HOST` | `0.0.0.0` | Listener address. With `AIPLEX_DEV_MODE=true` it must be `127.0.0.1`, `::1` or `localhost`, or startup fails; left unset it is then `127.0.0.1`. |
| `AIPLEX_IDLE_TIMEOUT` | `90s` | How long the listener keeps an idle connection open. |
| `AIPLEX_DRAIN_TIMEOUT` | `25s` | How long open calls may still run after `SIGTERM`. See [Graceful shutdown](../library/production-qualification.md#graceful-shutdown-and-drain). With the Helm chart set `api.drainTimeout` instead. |
| `AIPLEX_DEV_MODE` | `false` | Development authentication. Never enable in a cluster. |
| `AIPLEX_PUBLIC_URL` | empty | Trusted HTTPS origin of the API. Needed for `aiplex connect`, client metadata and overview routes. |
| `AIPLEX_TENANT_ID` | empty | Trusted single-tenant binding |
| `TLS_CERT_FILE`, `TLS_KEY_FILE`, `CLIENT_CA_FILE` | empty | Serving certificate, key and client CA |
| `CONSOLE_ORIGINS` | empty | Comma-separated Console origins for CORS. Empty disables cross-origin reads in production and allows only loopback `http` origins in development mode. List the Console origin explicitly for revision-checked edits. |
| `TRUSTED_PROXY_HOPS` | `0` | How many reverse proxies in front of the API append to `X-Forwarded-For` (at most 16). `0` ignores the header, and the rate limits take everybody behind a load balancer who is not signed in for one caller. See [server variables](../library/helm-identity-config.md#server-environment-variables). |
| `LOG_LEVEL` | `info` | The least severe lines to write: `trace`, `debug`, `info`, `warn`, `error`, `fatal` or `panic`. `disabled` writes none. |
| `LOG_FORMAT` | `auto` | `auto` writes readable lines in development mode and JSON otherwise. `console` always writes readable lines, `json` always JSON. |
| `OTEL_EXPORTER_OTLP_ENDPOINT` and the other standard `OTEL_*` variables | empty | OpenTelemetry export. Off unless an endpoint is set. See [Observability](../library/observability.md). `OTEL_ENDPOINT` is a deprecated alias of `OTEL_EXPORTER_OTLP_ENDPOINT`. |
| `AIPLEX_TRACE_PROPAGATE_UPSTREAM` | `true` | Send W3C `traceparent`/`tracestate` on upstream model, tool and agent requests. `false` strips them. |
| `AIPLEX_METRICS_TOKEN` | empty | Bearer secret for `GET /metrics`. Unset, the route answers 503 (except in development mode). |
| `AIPLEX_CALLER_RATE_LIMIT_RPM` | `200` | Requests per minute and caller on gateway routes (`/ap/...`, `/api/v1/egress/evaluate`, `/otlp/...`). `1200` in development mode, where `0` turns both limits off. |
| `AIPLEX_ADMIN_RATE_LIMIT_RPM` | `600` | Requests per minute and caller on all other routes. Unset, it is the gateway limit when that is higher than `600`. Probes and service callbacks are not limited. |
| `AIPLEX_RATE_LIMIT_BACKEND` | `memory` | Where these requests are counted: `memory` (each replica for itself) or `store` (verified callers for all replicas, in PostgreSQL or SQLite; if the database fails, each replica applies the limit on its own). See [Per-caller rate limits](../library/high-availability.md#per-caller-rate-limits). |
| `AIPLEX_READ_HEADER_TIMEOUT` | `10s` | How long a client may keep the server waiting for the next part of its request: for the headers, then for the body (`408 REQUEST_BODY_TIMEOUT`). Keep it below `AIPLEX_DRAIN_TIMEOUT`. |
| `AIPLEX_MAX_IN_FLIGHT`, `AIPLEX_MAX_QUEUED`, `AIPLEX_QUEUE_TIMEOUT` | `512`, `256`, `2s` | Process-wide load shedding for gateway traffic (`503 SERVER_OVERLOADED`, protocol-native on `/ap`). One caller can hold at most three quarters of the slots. |
| `AIPLEX_MAX_IN_FLIGHT_BODY_BYTES` | `0` | Largest sum of the request bodies of the gateway calls that are open in the process, at most 1 TiB. `0` takes an eighth of the Go memory limit (`GOMEMLIMIT`), and means no limit if there is none. A call whose body does not fit gets `503 SERVER_OVERLOADED`. One caller can hold at most three quarters. |
| `AIPLEX_UPSTREAM_BREAKER_FAILURES`, `AIPLEX_UPSTREAM_BREAKER_COOLDOWN`, `AIPLEX_UPSTREAM_BREAKER_MAX_COOLDOWN` | `5`, `30s`, `1m` (or the cooldown if that is longer) | Circuit breaker of each access-point model with one backend, per replica: after this many consecutive failures of the provider (`5xx`, broken connections and streams; not `429`), its calls get `503 NO_BACKEND_AVAILABLE` with `Retry-After` before quota admission and before anything is sent, until a probe succeeds. Each failed probe doubles the cooldown, up to the maximum. `0` failures turns it off; the cooldowns are `1s` to `1h`. Routed models set theirs per model. See [models with one backend](../library/reliability-and-routing.md#models-with-one-backend). |
| `AIPLEX_BREAKER_BACKEND` | `memory` | Who learns that a circuit breaker opened, for routed and single-backend models: `memory` (each replica for itself) or `store` (open breakers are shared in PostgreSQL or SQLite). The API does not start with `store` on another storage backend. If the database fails or is slow, each replica uses its own breaker. |
| `AIPLEX_ADMIN_MAX_IN_FLIGHT`, `AIPLEX_ADMIN_MAX_QUEUED` | `64`, `64` | Slots and queue reserved for routes that need a role or a shared secret, and as many again for the routes that any signed-in caller may use. Neither gateway traffic nor ordinary callers can take the operators' slots. `AIPLEX_ADMIN_MAX_IN_FLIGHT=0` puts every request in the gateway lane. See [load shedding](../library/high-availability.md#load-shedding). |
| `AIPLEX_MAX_HEADER_BYTES` | `65536` | Largest request header block, at most 16 MiB. |
| `AIPLEX_MAX_CONTROL_BODY_BYTES` | `1048576` | Largest request body on control-plane routes, at most 64 MiB. Uploads with their own documented bound (skill bundles, bulk adjustments, seat rosters) use that. |
| `AIPLEX_MAX_MODEL_BODY_BYTES`, `AIPLEX_MAX_AGENT_BODY_BYTES` | `8388608`, `8388608` | Largest model and agent request body, at most 256 MiB each. |
| `AIPLEX_OTLP_MAX_BODY_BYTES` | `8388608` | Largest OTLP body as sent, 1 KiB to 64 MiB; decompressed, four times that. |

## Modules and files

| Variable | Default | Meaning |
| --- | --- | --- |
| `AIPLEX_MODULES` | `mcplex,a2aplex,llmplex,skillsplex,clientplex,networking,inspectionplex` | Enabled modules. Add `quotaplex` to opt in to QuotaPlex; an empty list starts the shared shell only. |
| `AIPLEX_MODULE_MANIFEST` | empty | Manifest for external module services; see [Independent modules](../library/modules.md) |
| `AIPLEX_ROLE_BINDINGS_FILE` | empty | Role bindings file |
| `AIPLEX_IDENTITY_PROVIDERS_FILE` | empty | Mounted identity provider configuration |
| `AIPLEX_CONNECTIONS_FILE` | empty | Connected module providers and connections, and the [time limits for upstream calls](../library/connected-plexes.md#time-limits-for-upstream-calls) |
| `AIPLEX_CATALOG_SEED_FILE` | empty | JSON file of catalog templates added at startup. An unreadable file stops startup. |
| `AIPLEX_DISABLE_DEFAULT_CATALOG_SEED` | `false` | `true` leaves out the built-in model and skill templates. |
| `AIPLEX_MCP_REGISTRY_URL` | empty | MCP registry whose servers the catalog also lists. Importing one is described in [MCP registry import](../library/mcp-registry-import.md). |
| `AIPLEX_QUOTA_FILE` | empty | Operator quota configuration |
| `AIPLEX_QUOTA_POLICY_HANDOVER` | `0` (disabled) | At most `1h`. How long replicas with the previous quota policy keep serving after this process has activated a new revision. See [roll out a changed policy](/docs/library/quotaplex-integration#roll-out-a-changed-policy). |
| `AIPLEX_QUOTA_CLIENT_DISCONNECT_SETTLE_AFTER` | `0` (disabled) | `1m` to `720h`. Calls whose client disconnected before the final usage report are settled after this time, with what the provider reported or an estimate. The settlement is final, so use more than the longest call takes. See [calls without a final usage report](/docs/library/quotaplex-integration#calls-without-a-final-usage-report). |
| `AIPLEX_QUOTA_UNKNOWN_AUTO_EXPIRE_AFTER` | `0` (disabled) | `1m` to `720h`. The same for every call whose outcome is unknown, also after a client disconnected if this time is the shorter one. A call that the provider ended with an error or without usage does not wait. Batches that wait for results and calls answered by another model than the admitted one are not settled by age. |

## Identity

| Variable | Default | Meaning |
| --- | --- | --- |
| `JWT_ISSUER`, `JWT_AUDIENCE`, `JWT_JWKS_URL` | empty | Pinned token verification. The JWKS URL must be HTTPS. Alternative to `AIPLEX_IDENTITY_PROVIDERS_FILE`. |
| `AIPLEX_OAUTH_SESSION_CACHE_TTL` | `5m` | How long a replica uses a delegated OAuth token without reading the stored session again (`0` reads it for every call, max `5m`). A sign-out or a new sign-in applies to every replica at once, whatever the value. |
| `AIPLEX_OAUTH_SESSION_LOCATION`, `AIPLEX_OAUTH_SESSION_KMS_KEY` | empty | Optional Secret Manager region and Cloud KMS CryptoKey for delegated OAuth sessions (grant `roles/cloudkms.cryptoKeyEncrypterDecrypter` to the Secret Manager service agent `service-<PROJECT_NUMBER>@gcp-sa-secretmanager.iam.gserviceaccount.com`). |
| `AIPLEX_REQUIRE_REGISTERED_TENANT` | `false` | `true` requires an active directory entry for the deployment's own tenant too. See [tenant authority](../library/tenant-authority.md#register-and-suspend-tenants). |
| `AIPLEX_REQUIRE_ACCESS_POINT` | `false` | `true` refuses managed model, tool and agent calls that do not come through an access point. |
| `AIPLEX_IAP_ENABLED`, `AIPLEX_IAP_REQUIRED` | `false`, `false` | Accept, or require, a verified Google Cloud IAP assertion. See [server variables](../library/helm-identity-config.md#server-environment-variables). |
| `AIPLEX_IAP_AUDIENCE`, `AIPLEX_IAP_ACCESS_LEVELS` | empty | Exact audience, and comma-separated access levels, the IAP assertion must carry |
| `AIPLEX_BAIC_PROCESS_VERIFIER_FILE` | empty | Public keys for [signed process assertions](../library/business-ai-code-process-verification.md) on Business AI Code requests |
| `IDENTITY_WORKFORCE` | `true` | Accept workforce identities |
| `TRUST_DOMAIN` | `aiplex-prod.global` | Workload identity trust domain |
| `WIF_POOL` | `aiplex-agents` | Workload identity federation pool |
| `WORKFORCE_POOL_ID` | `aiplex-users` | Workforce pool |
| `HYDRA_ADMIN_URL`, `HYDRA_PUBLIC_URL` | `http://hydra-admin:4445`, `http://hydra-public:4444` | Ory Hydra |
| `KRATOS_ADMIN_URL`, `KRATOS_PUBLIC_URL` | `http://kratos-admin:4434`, `http://kratos-public:4433` | Ory Kratos |

How to mount these in a cluster, and the agent and user federation variables, are in [Mount identity and connection configuration](../library/helm-identity-config.md).

## Storage and gateway

| Variable | Default | Meaning |
| --- | --- | --- |
| `AIPLEX_STORAGE_BACKEND` | `auto` | `memory`, `sqlite`, `postgres` or `firestore`; `auto` picks from the variables below. See [storage and databases](../library/storage-and-databases.md#configuration). |
| `AIPLEX_DATABASE_URL`, `AIPLEX_SQLITE_PATH` | empty | PostgreSQL connection string (a secret), or SQLite file path |
| `AIPLEX_DB_MAX_OPEN_CONNS`, `AIPLEX_DB_MAX_IDLE_CONNS` | `25`, `10` | PostgreSQL connections per replica: the most open at once, and the most kept idle. Size the first against the server's `max_connections` and the replica maximum. |
| `AIPLEX_DB_CONN_MAX_LIFETIME`, `AIPLEX_DB_CONN_MAX_IDLE_TIME` | `30m`, `5m` | When an open, or an idle, PostgreSQL connection is replaced |
| `GCP_PROJECT` | empty | Project for Firestore |
| `FIRESTORE_DATABASE` | `(default)` | Firestore database. `FIRESTORE_EMULATOR_HOST` points the client at the emulator. |
| `GATEWAY_NAMESPACE`, `GATEWAY_NAME` | `aiplex-system`, `aiplex-gateway` | Envoy AI Gateway that generated routes attach to |
| `K8S_CLUSTER_DOMAIN`, `WORKLOAD_PORT` | `cluster.local`, `8080` | Cluster DNS domain and container port in the manifests and routes the deploy engine generates |

## Usage and budgets

| Variable | Default | Meaning |
| --- | --- | --- |
| `AIPLEX_USAGE_RETENTION` | `2160h` | How long usage records stay visible. See [pagination and retention](../library/storage-and-databases.md#pagination-and-retention). |
| `AIPLEX_USAGE_MASK_SALT` | empty | Key for the pseudonyms FinOps viewers see (a secret). Unset, every process makes its own, so pseudonyms differ between replicas and after a restart. |
| `AIPLEX_SELF_SERVICE_TOPUP_URL` | empty | Page the top-up link of a [budget refusal](../library/budgets.md#what-a-refusal-reveals) opens. Empty uses `<AIPLEX_PUBLIC_URL>/me/budgets`. |
| `AIPLEX_TOPUP_APPROVER_GROUPS` | empty | Comma-separated groups that may decide top-up requests besides admins and deployers |
| `AIPLEX_TOPUP_SURVEY_QUESTIONS_JSON` | empty | Questions a top-up request must answer, as a JSON list of up to 16 |
| `AIPLEX_BIGQUERY_PROJECT`, `AIPLEX_BIGQUERY_DATASET`, `AIPLEX_BIGQUERY_TABLE` | empty | Destination of the [BigQuery copy](../library/usage-ledger.md#non-blocking-metadata-only-bigquery-rest-v2-tee) of usage records; all three or none |
| `AIPLEX_BIGQUERY_ENDPOINT` | empty | Replaces Google's API endpoint. HTTPS, except on loopback. |
| `AIPLEX_BIGQUERY_QUEUE_SIZE`, `AIPLEX_BIGQUERY_BATCH_SIZE` | `4096`, `100` | Rows waiting in memory before new ones are dropped, and rows per request |
| `AIPLEX_BIGQUERY_FLUSH_INTERVAL`, `AIPLEX_BIGQUERY_REQUEST_TIMEOUT` | `1s`, `5s` | Longest wait before a partial batch is sent, and the timeout of each request |
| `AIPLEX_BILLING_ACCOUNT` | empty | Google Cloud billing account (`XXXXXX-XXXXXX-XXXXXX`) whose prices the [billing routes](../library/price-sync.md#from-the-api-and-console) sync. Read with the API's own Google identity. |
| `AIPLEX_BILLING_EXPORT_TABLE` | empty | Cloud Billing export table (`project.dataset.table`) the [billing routes](../library/usage-ledger.md#from-the-api-and-console) reconcile against |
| `AIPLEX_BILLING_SERVICE` | `C7E2-9256-1C43` | Google billing service id whose SKUs are synced (Vertex AI) |
| `AIPLEX_BILLING_JOB_PROJECT` | empty | Project that runs the reconciliation query. Empty uses the export table's project. |
| `AIPLEX_BILLING_PRICING_ENDPOINT`, `AIPLEX_BILLING_BIGQUERY_ENDPOINT` | empty | Replace the Cloud Billing and BigQuery endpoints (for tests). HTTPS, except on loopback in development mode. |

## Audit log and attestations

| Variable | Default | Meaning |
| --- | --- | --- |
| `AIPLEX_AUDIT_SIGNING_KEY_PEM`, `AIPLEX_AUDIT_SIGNING_KEY_FILE` | empty | Ed25519 private key (PKCS #8, PEM; a secret), or a file that holds it. It signs audit checkpoints, the last line of an audit export and top-up receipts. Without it checkpoints answer `503 AUDIT_CHECKPOINT_UNAVAILABLE`, and exports and receipts are unsigned. Development mode makes a key at each start. |
| `AIPLEX_AUDIT_SIGNING_KEY_ID` | `aiplex-audit-primary` | Name of the key in everything it signs |
| `AIPLEX_AUDIT_ALLOW_EPHEMERAL_SIGNER` | empty | `1` makes a new key at each start if none is set. Replicas then sign with different keys. |
| `AIPLEX_ATTESTATION_RUNNER_PUBKEY_PEM` | empty | Ed25519 public key (PKIX, PEM) of the runner whose signed attestations are accepted. Without it they are refused, except in development mode. |
| `AIPLEX_ATTESTATION_ALLOW_UNPINNED_KEY` | empty | `1` accepts attestations signed with any key. Each brings the public key that checks it, so this proves only that it was not changed. |

## CLI contexts

The CLI keeps named contexts in `~/.aiplex/`:

```bash
aiplex config set-context prod --url https://aiplex.example.com
aiplex config use-context prod
aiplex config show
```

`--url` and `--token` (environment `AIPLEX_URL` and `AIPLEX_TOKEN`) override the current context for one command. See the [CLI reference](../reference/cli/config.md).

## aiplex-authz

The `ext_authz` service has its own settings (`JWT_ISSUER`, `JWT_AUDIENCE`, `JWT_JWKS_URL`, `AUTHZ_BIND`, `PORT`, `AUTHZ_DEV_MODE`, `DENIAL_WEBHOOK_URL`); see [Authorization policy](./authorization-policy.md).
