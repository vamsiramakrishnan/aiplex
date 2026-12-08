# Marketplace and analytics

AIPlex provides a unified, tenant-scoped marketplace catalog (`GET /api/v1/marketplace`) and an authoritative usage analytics endpoint (`GET /api/v1/marketplace/analytics`) across skills, MCP tool connections, and agents.

Catalog entries pass through fail-closed sharing and policy checks with secret-free sanitization. Analytics separates authoritative managed telemetry (`source=managed` and `source=egress_callout`) from advisory client-reported telemetry (`source=reported`) and preserves `unknown` (`null` or omitted in JSON; `unknown` in CLI tables) rather than manufacturing zeros.

For overall implementation status, see [project status](project-status.md). For shared skills and A2A agent trust rules, see [A2A and Skills discovery and reported history](a2a-skills-audit.md).

---

## Unified multi-plane catalog (`GET /api/v1/marketplace`)

One catalog query aggregates assets across three planes (`pkg/marketplace`):

| `plane` | Resource kinds aggregated | Notes |
| --- | --- | --- |
| `skill` | `skill` | Versioned, SHA-256 content-addressed `SKILL.md` bundles managed by SkillsPlex. |
| `tool` | `tool-connection` | Saved MCP/tool connections; visibility defaults to `private` unless governed by a companion `tool-connection-acl` resource. |
| `agent` | `shared-agent`, `agent-connection` | Combines immutable versioned `SharedAgent` definitions with saved `agent-connection` resources (`agent-connection-acl` controls sharing). |

### Request parameters

| Query parameter | Allowed values / format | Notes |
| --- | --- | --- |
| `plane` | `skill`, `tool`, `agent` | Omit to return entries across all three planes. |
| `q` or `query` | Substring | Case-insensitive match on asset ID, name, description, or capabilities. Passing conflicting non-empty `q` and `query` values fails with `400 INVALID_QUERY`. |
| `tag` | `key=value`, `key:value`, or `key` | Matches asset tags after sensitive-key sanitization. |
| `min_trust_tier` | `unverified`, `emerging`, `trusted`, `verified` | Filters out entries below the requested earned trust rank (and `quarantined` entries). |
| `visibility` | `private`, `shared`, `tenant` | Filters by sharing grant visibility. |
| `include_unadmitted` | `true` or `false` (default `false`) | Operator-only (`admin` or `deployer` role, or dev mode) override to show policy-denied or quarantined entries. Non-operators and `CallerAgent` receive `403 FORBIDDEN`. |
| `limit` | Integer `1..200` (default `50`) | Page size (`DefaultLimit = 50`, `MaxLimit = 200`). |
| `offset` | Non-negative integer | Zero-based offset into the sorted, authorized result set. |

Entries are sorted deterministically by descending earned trust tier rank, then name, ID, plane, and `resource_kind`. The response (`CatalogPage`) returns `entries`, `total`, `limit`, and `offset`.

### Catalog entry fields and secret-free sanitization

Each `CatalogEntry` uses an explicit field allowlist so upstream credentials, OAuth client secrets, auth headers, `identity_ref`, `secret_ref`, and upstream connection endpoints never appear in catalog responses:

- `id`, `plane`, `resource_kind`, `name`, `description` (omitted if empty), `latest_version`, `latest_digest`
- `owner` (`principal_id`, `group_ids` when present), `visibility` (`private`, `shared`, or `tenant`)
- `tags` and `capabilities` (stripped of sensitive key prefixes/substrings such as `identity_ref`, `secret`, `token`, `password`, `credential`, `authorization`, `endpoint`, or URLs with userinfo)
- `trust_tier`, plus optional earned-trust metrics `trust_score`, `sample_count`, and `distinct_groups`

---

## Fail-closed authorization

Every catalog and analytics request derives its tenant exclusively from verified caller identity (`ResolveTenant`). Cross-tenant reads are never permitted.

1. **Sharing grants (`private` / `shared` / `tenant`)**:
   - Shared skills and shared agents enforce their embedded sharing grants for the verified principal and workforce groups.
   - `tool-connection` and `agent-connection` entries evaluate their companion `tool-connection-acl` / `agent-connection-acl` resource; connections without a valid companion ACL default fail closed to `private` (owner-only unless an operator requests `include_unadmitted=true`).
2. **Caller `AccessPolicy` filtering**:
   - Compiled access policies for the tenant are evaluated per `(plane, resource_kind, id)` for the verified caller.
   - If the policy store cannot be loaded, `GET /api/v1/marketplace` fails closed with `503 ACCESS_POLICY_UNAVAILABLE` rather than falling back to unfiltered visibility.
   - Assets denied by policy are removed from results unless an operator supplies `include_unadmitted=true`. Even then, internal evaluator errors always fail closed.
3. **Quarantine and operator gating**:
   - Quarantined assets (`trust_tier = "quarantined"`) are excluded for non-operators even when no `min_trust_tier` filter is set.
   - Supplying `include_unadmitted=true` as a non-operator (or as a delegated `CallerAgent`) fails with `403 FORBIDDEN` and emits a content-free `policy.denial` alert.

---

## Authoritative vs advisory analytics (`GET /api/v1/marketplace/analytics`)

`GET /api/v1/marketplace/analytics` requires an operator role (`admin` or `deployer`, or dev mode) and a configured usage ledger. Non-operators receive `403 FORBIDDEN` (and emit a `policy.denial` alert); deployments without a usage ledger return `503 LEDGER_UNAVAILABLE`.

| Query parameter | Format / constraint | Notes |
| --- | --- | --- |
| `plane` | `skill`, `tool`, `agent` | Restrict analytics rows to one plane. |
| `resource_id` | Asset ID | Restrict analytics to a single skill, tool connection, or agent ID. |
| `since` | RFC 3339 timestamp | Inclusive lower bound `[since, until)`. |
| `until` | RFC 3339 timestamp | Exclusive upper bound; must be strictly after `since` (`400 INVALID_QUERY` otherwise). |
| `include_reported` | `true` or `false` (default `false`) | Includes a separate advisory `reported_count` field on matching rows without altering authoritative metrics. |
| `limit` | Integer `1..200` (default `50`) | Maximum rows returned. |

### Separation of authoritative and advisory sources

- **Authoritative sources (`source=managed` and `source=egress_callout`)**: every invocation count (`invocations`, `ok_count`, `error_count`, `denied_count`), `success_rate`, `unique_principals`, `unique_groups`, `latency_p50_ms`, `latency_p95_ms`, `currency`, `known_cost_minor`, `total_cost_minor`, `unknown_cost_count`, and version deltas (`deltas`) are computed exclusively from managed gateway records and settled enforced-egress callout records (`source=egress_callout`).
- **Advisory telemetry (`source=reported`)**: client-reported skill invocations, reported A2A delegations, and OTLP `source=reported` records are excluded by default. When `include_reported=true` is requested, they appear solely in the separate `reported_count` field and never inflate `invocations`, `success_rate`, cost, latency, or earned trust.

### Exact costs, nearest-rank latencies, and version deltas

- **Fixed-scale decimal cost totals**: `known_cost_minor` sums known fixed-scale minor units using exact arbitrary-precision integers (`math/big.Int`) when all non-zero priced records share a single `currency`. If records mix currencies, `currency`, `known_cost_minor`, and `total_cost_minor` are all omitted (`null`). If any authoritative record in the row lacks a price (`unknown_cost_count > 0`), `known_cost_minor` reports the known subtotal while `total_cost_minor` stays omitted (`null`).
- **Nearest-rank latencies**: `latency_p50_ms` and `latency_p95_ms` are computed over recorded authoritative durations using nearest-rank indexing (`ceil(p * N) - 1`).
- **Bounded ledger scan**: `AnalyticsService.Report` reads at most 256 ledger pages, 100,000 matched records, or 200,000 scanned records per query and sets `truncated: true` if any cap is reached.
- **Version deltas (`deltas`)**: for multi-version `skill` and `agent` assets (`shared-agent` / `skill`), consecutive observed `(version, digest)` pairs emit a `VersionDelta` entry comparing `from_success_rate`, `to_success_rate`, `success_rate_delta`, `from_p95_ms`, and `to_p95_ms` across adjacent digests.

---

## Unknown-vs-zero fidelity

Across both catalog and analytics APIs, missing evidence is explicitly distinguished from a measured zero:

| Surface & field | When evidence is absent or ambiguous | When measured zero is valid |
| --- | --- | --- |
| Catalog `trust_score`, `distinct_groups` | Omitted (`null`) until computed from managed evidence | Reported only after digest-pinned managed telemetry runs |
| Catalog `sample_count` | Omitted (`null`) when no usage ledger is wired | `0` when a canonical digest exists and a ledger is wired with zero matching uses |
| Analytics `success_rate` | Omitted (`null`) when `ok_count + error_count + denied_count == 0` | `0` when known error/denied outcomes exceed zero with zero `ok_count` |
| Analytics `latency_p50_ms`, `latency_p95_ms` | Omitted (`null`) when no invocations recorded a duration | `0` when recorded durations are 0 ms |
| Analytics `total_cost_minor` | Omitted (`null`) whenever `unknown_cost_count > 0` or currencies are mixed | `0` when all invocations are verified single-currency zero cost |
| Analytics `known_cost_minor`, `currency` | Omitted (`null`) when currencies are mixed or no costs are known | Set when a single currency is observed |
| Analytics `reported_count` | Omitted unless `include_reported=true` and `source=reported` rows exist | Not synthesized as `0` when absent |

The CLI (`aiplex marketplace list` and `aiplex marketplace analytics`) formats omitted fields as `unknown` and prints explicit warnings for `truncated: true`, `unknown_cost_count > 0`, and advisory `reported_count` columns.

---

## CLI reference

```sh
# Discover admitted skills, tools, and agents visible to your identity
aiplex marketplace list
aiplex marketplace list --plane tool --min-trust-tier trusted --query github
aiplex marketplace list --plane agent --tag team=platform --limit 25 --offset 0 -o json

# Operators: include unadmitted/quarantined entries for auditing
aiplex marketplace list --include-unadmitted

# Operators: inspect authoritative usage analytics and version deltas
aiplex marketplace analytics --since 7d
aiplex marketplace analytics --plane skill --resource-id code-review --since 24h --until 1h
aiplex marketplace analytics --since 24h --include-reported -o json
```

- `aiplex marketplace list` flags: `--plane`, `--query`, `--tag`, `--min-trust-tier`, `--visibility`, `--include-unadmitted`, `--limit`, `--offset` (`-o json` for raw `CatalogPage` JSON).
- `aiplex marketplace analytics` flags: `--plane`, `--resource-id`, `--since` (duration such as `24h` / `7d`, or RFC 3339), `--until` (duration ago such as `1h`, or RFC 3339), `--include-reported`, `--limit` (`-o json` for raw `AnalyticsReport` JSON).

---

## Read-only MCP server tools (`aiplex mcp serve`)

`aiplex mcp serve` exposes the marketplace endpoints and source-distinguished usage queries as read-only MCP tools to connected coding harnesses:

- **`search_marketplace`**: queries `GET /api/v1/marketplace` with `plane`, `query`, `tag`, `min_trust_tier`, `visibility`, `include_unadmitted`, `limit`, and `offset`.
- **`marketplace_analytics`**: queries `GET /api/v1/marketplace/analytics` with `plane`, `resource_id`, `since` (duration or RFC 3339), `until` (duration or RFC 3339), `include_reported`, and `limit` (`truncated`, `deltas`, and omitted unknown fields preserved).

### Skill activation corroboration (`activations`)

When `include_reported=true` and reported `plane=skill` rows are present, matching rows include an
advisory `activations` breakdown (`SkillActivationAnalytics`):

- **Corroborated vs uncorroborated counts**: `reported_activations` counts every reported skill
  activation (and `codex.skill.injected` Delta count, excluding `plugin_installed`/`plugin_loaded`
  lifecycle rows tracked separately under `plugin_installed_count` / `plugin_loaded_count`).
  `corroborated_activations` counts only those sharing a non-empty `trace_id` with a managed `PlaneLLM`
  exchange of the same tenant and verified principal that carried a propagated client span
  (`caller_span_id != ""`).
- **Triggers**: `trigger_explicit`, `trigger_proactive`, `trigger_nested`, `trigger_unknown` (and
  `corroborated_*` counterparts) preserve the harness-reported activation mode without promoting earned trust.
- **Deduplicated LLM attribution**: unique `PlaneLLM` managed records matched across corroborated traces
  contribute once each to `managed_llm_records`, `managed_tokens`, `managed_cache_hit_ratio`,
  `managed_uncached_input_tokens`, and `managed_cost` (retaining `unknown` whenever any trace token
  or cost counter is missing or mixed-basis/currency; `unknown` never coerces to zero).
- **CLI rendering**: `aiplex marketplace analytics --include-reported` conditionally adds
  `CORROBORATED`, `TRIGGERS (E/P/N/U)`, `ATTR LLM COST`, and `ATTR CACHE` columns when any returned row
  carries `activations`.
- **`usage_summary` and `usage_records`**: accept `source` values `"managed"`, `"reported"`, and `"egress_callout"` so agents and operators can inspect enforced-egress settlement records separately from gateway-proxied (`managed`) and client-reported (`reported`) usage.

---

## Validation status

Marketplace catalog aggregation, fail-closed sharing/policy filtering, sensitive-key sanitization, operator gating (`403 FORBIDDEN` + `policy.denial` alert), exact decimal cost arithmetic, nearest-rank percentiles, mixed-currency unknown-cost omission, version deltas, CLI rendering, and `aiplex mcp serve` tool dispatch are verified by hermetic Go unit and API tests (including `-race` in `pkg/marketplace`, `internal/api/marketplace_test.go`, `internal/api/wave2a_cohesion_test.go`, and `internal/mcpserve`). Live production PostgreSQL/cloud multi-tenant telemetry pipelines were not executed in CI.
