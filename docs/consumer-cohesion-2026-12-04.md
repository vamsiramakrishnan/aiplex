# Consumer cohesion: 4 December 2026

> **Status update (10 December 2026, v0.4.1):** The original 4 December audit below tracked consumer-consistency findings and backend handoffs (`H1–H17`) against PR #32 / PR #33. Subsequent v0.4.0 and v0.4.1 waves resolved all backend handoffs `H1–H17` (including live deployment readiness probing for `H10` and additive `TenantID` scoping on `/api/v1/agents` for `H16`), OpenAPI and Go/Python/TypeScript SDK parity, the contested CLI/MCP items, and the Console findings (`console/src/`). Verification is hermetic (unit, `-race`, contract fixtures, stub servers, Vitest, Pytest, Cargo, and local mock e2e), not live cloud qualification.

The original audit used PR #32 (`improve/enforced-inspection-2026-12-04`) at
`6bd28bc281a33861f70b58badaaee0169aff4c21`. At that baseline, the consumer integration also included
PR #33's published [tenant-authority behavior](tenant-authority.md) without changing the server, authorization model, quota, persistence, or Console. The tables below preserve the historical 4 December findings alongside their current v0.4.0 resolution state and test evidence.

The consumer integration preserves the existing symbolic tenant/authority error code from MCP response
headers when the JSON-RPC body carries a numeric protocol code. Oversized Python `Retry-After`
metadata is ignored without replacing the API refusal. CLI recovery distinguishes missing or
mismatched tenant admission from authority that changed after admission; it does not assume
that granting a role fixes either case.

The Console findings originally targeted PR #29 (`console/src`); those fixes landed in Wave 6 alongside the Console cohesion test suites.

## What each stage proves

A request passes through stages that need different evidence. The consumers now keep them apart.

| Stage | Evidence | What it does not prove |
| --- | --- | --- |
| Configured | A stored record at a revision (`resources get`, `access-points get`). | That anything can authenticate, is admitted or runs. |
| Authenticated | The API's answer to `/api/v1/iam/whoami` for this token. `aiplex doctor` says "Authenticated" only after that call. | A token in the credentials file proves nothing until the API accepts it. |
| Authorized | The server's policy decision for the specific caller, tenant, target and operation. A role refusal (`FORBIDDEN`, `ADMIN_REQUIRED`) differs from a tenant, trust, share or model refusal; the CLI explains each by its code. | A grant does not admit a caller to an access point. |
| Admitted | The attempt's tenant lifecycle and current-authority checks, together with applicable access-point and quota checks. | A caller view or role badge is not execution admission; admission does not dispatch anything. |
| Dispatched | Managed execution evidence that establishes provider dispatch, with the AIPlex request ID. A write that timed out has an unknown outcome: it may have run. | A managed record may describe a refusal before dispatch; recorded or reported history (`a2a delegations record`, `skills record-invocation`) is not dispatch. |
| Measured | Managed ledger records with an exact cost and a basis; unknown cost is counted, not zeroed. | Reported usage is not settlement; a truncated scan gives lower bounds; cancellation does not prove a refund. |

## Gap matrix

Sixty-seven findings came from five audits (errors, pagination, lifecycle states, terms and mutations). A second
reader checked each one against the code; one was refuted and is left out. The tables group the rest by what
happened to them: fixed in this branch (with the commit), proposed to the backend owner, proposed for the Console,
or waiting on files that PR #29 changes.

### Fixed in this branch

| Finding | Stage | Before (source) | Impact | Now | Commit |
| --- | --- | --- | --- | --- | --- |
| Revision conflicts classified by status | configure | Python and TypeScript `is_revision_conflict` were true for any 409 and false for 412; Go missed a 412 with no code (`sdk/*/errors`) | Clients retried `QUOTAPLEX_REQUIRED` or `BUDGET_HAS_CHILDREN` as stale writes and missed stale configuration writes | `REVISION_CONFLICT` with 409 or 412, or a 412 with no code; `isRevisionRequired` for 428; one fixture read by all three SDKs | `58ed7ef` |
| Error fields read from the body only | cross-cutting | Python and TypeScript ignored `X-Aiplex-Error-Code`, the request-ID headers and `Retry-After` | Plain-text refusals had no code; no request ID to quote | Header fallbacks and `retry_after` / `retryAfterMs` in every SDK | `58ed7ef` |
| CLI conflict advice ignored the verb | configure | Every 409 said "run the command again" (`cmd/aiplex-cli/errors.go`) | Re-running `create` or a pinned `replace` cannot succeed | Advice follows `create`, `replace`, pinned and unpinned `apply`; non-revision 409s are explained by their own message | `58ed7ef` |
| Support IDs only on 5xx | admit | Request and trace IDs printed only for server errors | A 403 or 409 could not be traced | Every API refusal ends with both IDs | `f90c4f9` |
| Every 403 read as a missing role | authorize | `explainForbidden` mapped all 403s to roles | Tenant, trust, share and model refusals sent people to the wrong fix | 403s explained by code (`TENANT_*`, `TRUST_POLICY_DENIED`, `SHARE_ACCESS_DENIED`, `MODEL_NOT_ALLOWED`, ...) | `f90c4f9` |
| Timed-out write reported as unreachable | dispatch | "did not answer in time; check the API is healthy" (exit 6) | A call that ran and was charged looked like it never happened | Writes that time out say their outcome is unknown and how to check the ledger; exit code unchanged | `f90c4f9` |
| Error contract undocumented | cross-cutting | `docs-site/docs/api/overview.md` said every error is JSON with a code | Integrators parsed refusals wrongly | Overview and `control-plane-contract.md` describe the envelope, headers and revision codes | `58ed7ef`, `f90c4f9` |
| Caller views decoded as records | configure | Go `ListAccessPoints` returned records with no spec and revision 0 for non-operators | Writing one back would create an empty access point | Refused by name in Go, Python and TypeScript; `access-points list` shows caller views | `6780049`, `3be734d` |
| Delegation and denial lists silently capped | cross-cutting | `list delegations` and `list denials` showed the newest 50 with no note | A truncated list read as complete | `--limit`, and a note when the page is as long as the limit | `6780049` |
| Legacy spellings ran silently | cross-cutting | `a2a delegate`, `resources put` and the positional revision form | `delegate` read as execution | Notes on stderr naming the canonical spelling; `a2a delegate` hidden from help | `22857b4` |
| `aiplex who` "never" and zero after a bounded scan | measure | `last_seen: null` printed "never"; zero-filled usage after a truncated scan printed 0; withheld usage said "ledger not configured" | Unknown and bounded read as known | "not found", "unknown", lower-bound note, and the right reason | `0455e58` |
| Usage filters conflated identities | measure | `--user` "User / principal", `--agent` "Agent / actor" | Workloads calling as themselves were searched under `--agent` | Help names principal, delegated actor and OAuth client | `60d3e43` |
| Price write-back dropped fields | configure | Python and TypeScript `ModelPrice` wrote only modeled fields | Editing a rate removed provider, window, batch and image selectors | Unmodeled fields written back from the price read; shared fixture checked by the API decoder | `b68cb72` |
| LLM route budget described as a limit | admit | API reference: "cost and token limits" | Operators believed spend was capped | Described as a warning-only threshold on reported usage | `8aa9c9f` |
| `aiplex status` cost, labels and delegation count | measure | `$%.2f` of a float that mixes bases, labeled "LLM"; all-time delegations under "Last 24h" | Sub-cent costs showed as $0.00; tool traffic shown as model spend | Exact per-currency, per-basis cost from the managed ledger summary; honest labels | `36dd7e6` |
| Skill invocation recorded as success | measure | No `--status`; the API defaults to success; output said "invoked" | A log entry became evidence of a successful run | `--status success|failed`, `--error`, a note when omitted; output says "recorded" | `88e48ea` |
| `doctor` "Authenticated" from a stored token | authenticate | `[pass] Authenticated` when a token was present | Expired tokens passed | Stored token reported as not yet verified, with its recorded expiry; a JWT whose own `exp` has passed is a warning; "Authenticated" only after whoami | `72dffd3` |
| Token lifetime ignored | authenticate | Every stored token recorded as lasting 24 hours; a refresh printed to standard output and dropped a refresh token the endpoint did not rotate (`cmd/aiplex-cli/cmd_login.go`, `target.go`) | One-hour tokens were not refreshed, so commands failed with 401 for the rest of the day; a refresh broke `-o json` | Recorded expiry is the JWT's `exp`, then `expires_in`, then 24 hours; refresh is silent and keeps the refresh token | `9787ec5` |
| `doctor` crashed on an undefined current context | configure | Unchecked map lookup (`cmd_doctor.go`) | The diagnostic command panicked | A `[FAIL]` naming `aiplex config use-context` | `8db983e` |
| whoami dropped tenant, actor and OAuth client | authenticate | Go, Python and TypeScript identity types kept only `actor_id` | Delegated calls looked like the principal's own | Separate Principal, Actor, OAuth client and Tenant lines; SDK fields | `17f5a10` |
| Full-spec writes printed "Updated" | configure | `create --update` and file applies replaced the whole spec | Operators expected a field merge | "Replaced"; help says omitted fields are removed | `9618c67` |
| Reported history labeled as fact | measure | Delegation fields "Caller", "User"; shared-agent references read as executed | Reported values read as verified | "reported" labels, reporter shown, references described as not executed | `ec7dcb5` |
| Agent family and directory terms undefined | cross-cutting | `aiplex agents` unqualified; no glossary rows for tenant, identity pool, group, funding account, budget | Four "agent" resources conflated | Glossary rows; `agents` help says OAuth registrations; `quota balance` says it reads a QuotaPlex counter by key | `2fcb44a` |
| File apply discarded the file's revision | configure | `access-points apply -f` and budget updates re-read the revision | A stale file overwrote concurrent edits | A record file's revision is sent as `If-Match` (pinned); `--expected-revision` on these commands; a bare spec still reads first; the output says which revision was expected | `5a66767` |
| Grant replacement re-read the revision | authorize | `agents user-scopes set` and `SetUserScopes` wrote at the latest revision | Concurrent grant revocations were undone | `--expected-revision` pins the write; without it the CLI prints the grants it removes and adds before writing; "Replaced grants" | `552f04b` |
| Group and user members of another identity provider | authorize | `budgets` and `access-points create` qualified every group and user with the operator's own provider and pool (`cmd_budgets.go`, `cmd_access_points_create.go`) | A group of another configured user identity provider never matched, so its members were not admitted and the budget never drew; the output did not say which provider was used | `--group-provider <user-provider-id>` derives the source and principal IDs from that provider's `issuer` and `principal_pool` with the server's own functions; an unknown provider is refused before any write; output names the provider used | `23f67b2` |

### Backend handoffs and resolution status

| Finding | Stage | Original baseline (4 Dec) | Impact | v0.4.0 resolution status (9 Dec) | Handoff |
| --- | --- | --- | --- | --- | --- |
| Two statuses for a stale revision | configure | 409 on resources, 412 on configuration, tenants, webhooks; two 428 codes | Clients key on status | **Resolved (backend, SDKs, CLI, Console):** `code` is discriminator; API handler tests verify `schemas/control-plane/testdata/errors.json` (`internal/api/error_contract_test.go`), matched by Go/Python/TS SDKs and Console `@aiplex/sdk/transport` helpers | H1 |
| Relayed request ID | measure | Invoke copied the runtime's `X-Request-Id` (`internal/api/connected.go`) | Wrong ID quoted to support | **Resolved (backend, SDKs, CLI):** `X-Aiplex-Request-Id` is preserved on all managed dispatch responses; upstream `X-Request-Id` is relayed as `X-Upstream-Request-Id` (`internal/api/access_point_headers.go`, `connected.go`, `TestH2DispatchHeadersOnInvokeAgentAndNativePaths`) | H2 |
| Dashboard stats | measure | Zeros without a ledger; all-time count as 24h; float USD; SSE zeros on store errors (`dashboard.go`, `sse.go`) | Unknown and partial read as known | **Resolved (backend, SDKs, CLI, Console):** `daily_*` are `null` when unavailable; `delegations_recorded_total` added alongside `a2a_delegations_24h`; `daily_cost` returns exact per-currency/basis `CostTotal` rows (`daily_cost_usd` deprecated); `daily_usage_truncated` surfaced; SSE sends `null` on store error (`TestH3AndH13DashboardAndRunsAndLLMExactCosts`) | H3 |
| Run filters after the cap | dispatch | `has_unknown_effects` filtered after `limit` (`runs.go`) | "No runs" proves nothing | **Resolved (backend, SDKs, CLI, Console):** `GET /api/v1/runs` scans up to 1,000 visible runs before filtering and returns `{runs, scanned, truncated, next_cursor}` (`cursor` and `limit <= 1000`, `TestH4RunsPreCapFilterAndCursorPagination`) | H4 |
| Audit store absent or truncated | cross-cutting | Originally 200 with no events and silent 10,000-row stop (`audit_api.go`) | Unavailable reads as empty | **Resolved (backend v0.3.1; CLI/MCP Wave 5; Console Wave 6):** `503 AUDIT_UNAVAILABLE` and NDJSON `ExportTrailer` (`complete`/`truncated`/`error`) surfaced in `aiplex audit list|export`, `list_audit_events` MCP tool, and `AuditLog.tsx` | H5 |
| Overview subjects | measure | Zero usage after a truncated scan; `last_seen` null overloaded; withheld usage read as unconfigured | Consumers cannot tell unknown from zero | **Resolved (backend, SDKs, CLI):** `usage: null` when `scan.Truncated`, `last_seen_state` (`seen`\|`not_found`\|`unknown`), and `ledgerUnavailableNote()` (`TestB16OverviewSubjectsChecksListAgentsErrorAndH6States`) | H6 |
| Tenant directory counts | measure | Originally 0 on a store error (`tenants.go`); resolved in PR #33 | Unreadable must not read as none | **Resolved (PR #33 + Wave 4/6):** Fail-closed `503 TENANT_UNAVAILABLE` / `TENANT_VIEW_UNAVAILABLE` (`internal/api/tenant_read_test.go`, [tenant authority](tenant-authority.md)) | H7 |
| No cursor on delegations and denials | cross-cutting | Newest 50 to 1000 only | Older history unreachable | **Resolved (backend, SDKs, CLI, MCP, Console):** `cursor` and `next_cursor` (with `X-Next-Cursor` / array compatibility when `cursor` omitted) on `/api/v1/a2a/delegations` and `/api/v1/dashboard/denials` (`TestH8CursorPaginationDelegationsAndDenials`) | H8 |
| Empty skill-invocation status | measure | Defaulted to `success` (`skills.go`) | Unobserved success | **Resolved (backend, SDKs, CLI, Console):** Omitted or `""` `status` records `"unknown"` server-side; explicit `"status": "unknown"` is refused with `400 INVALID_STATUS` (`TestH9SkillsDefaultStatusUnknownAndClientRejectsUnknown`) | H9 |
| Readiness and probe health asserted | configure | `running` set after apply; otel and IAP probes always healthy | Registration read as readiness | **Resolved (backend, SDKs, Console):** Platform `SubsystemProbe` adds `status` and reports `"not_checked"` (`Healthy: false`) for `otel` and `iap` (`internal/apiserver/server.go`); `models.Instance` adds `Readiness` (`not_checked`\|`ready`\|`not_ready`) populated in `DeployWithLabels` via `deploy.ReadinessProber` (`LiveK8sClient` queries Deployment readiness and fails closed to `not_ready`, while `NoOpK8sClient`/dry-run/`LLMPlex` stay `not_checked` without probing) and rendered in Go SDK + Console `InstanceDetail.tsx` (`internal/deploy/readiness_test.go`, `console/src/__tests__/instance_readiness.test.tsx`) | H10 |
| Agent selectors | admit | Any string accepted; overview matched aliases that admission ignored | Selectors that never match look valid | **Resolved (backend, Console):** Non-canonical agent selectors refused on new/changed writes (`subjects/agents/...`, `members/agents/...`); legacy entries stay readable and show `"never matches"` in overview (`TestH11CanonicalAgentSelectorsRefusedAndLegacyOverviewNeverMatches`) | H11 |
| Live authentication and reported identity | authenticate | `live_authentication` global; reported body IDs stored as verified IDs | Overstated verification | **Resolved (backend, SDKs, Console):** `live_authentication` resolved per tenant (`LiveForTenant`); reported body `user_id`/`agent_id` stored in `reported_attributes` instead of `principal_id`/`actor_id` (`TestH12PerTenantLiveAuthenticationAndReportedUsageAttributes`) | H12 |
| Float money fields | cross-cutting | `budget_usd_charged`, `daily_cost_usd`, route budget limits | Rounding and unknown-as-zero | **Resolved (backend, SDKs, CLI, Console):** Exact `Cost` / `CostTotal` siblings (`budget_charged`, `daily_cost`, `max_daily_cost`, `max_monthly_cost`, `total_cost`, `cost`) added with `null` for unknown; float fields deprecated (`TestH3AndH13DashboardAndRunsAndLLMExactCosts`, `TestH13LLMExactCostAndSanitized500Errors`) | H3, H13 |
| whoami omits reasons | authenticate | Tenant reason and group-known state absent; PR #33 fixed `tenancy_mode` omission | Missing evidence remains unknown | **Resolved (backend, SDKs, CLI, Console):** `tenant_unresolved_reason` (`ambiguous_grants`, `no_binding`), `identity.groups_known`, and `token_expires_at` added (`TestH14WhoAmIUnresolvedReasonGroupsKnownAndExpiry`) | H14 |
| Reported history attribution | measure | `PATCH` on a delegation recorded no updater; shared-agent references ambiguous (`a2a.go`, `pkg/agentplex`) | A completion looks like the reporter's | **Resolved (backend, SDKs, CLI, Console):** `POST` clears spoofed `updated_by`/`updated_at`; `PATCH` rejects unknown fields and stamps `updated_by` from verified identity + `updated_at` (`TestB16RunsLimitCapAndSanitizedErrorsAndA2ASkewClamp`); `tool_refs`/`subagent_refs` documented as declared/descriptive | H15 |
| Two tenant resolvers; deployment-wide agent registrations | authorize | PR #33 unified tenant selection; `/api/v1/agents` registrations deployment-wide | Resolver disagreement fixed; cross-tenant agent visibility open | **Resolved (PR #33 + H16):** Shared `auth.TenantPolicy` implemented; `models.Agent` adds additive `tenant_id` (`VisibleToTenant`), `AgentHandler` stamps verified tenant / hides cross-tenant registrations (`404`), and `AgentFederationHandler`, `AuthHandler` consent, `OverviewHandler`, `auth.LookupDelegatedAgent`, and `route_policy.go` enforce tenant isolation while keeping legacy unscoped (`""`) agents visible to `HomeTenant` (`internal/api/agents_tenant_test.go`, `internal/auth/wif_agent_tenant_test.go`) | H16 |
| User identity provider shadowed by static source | authorize | Static sources preempted user providers while `principal_pool` advertised `user-federation/<tenant>` | Wrong canonical principals derived | **Resolved (backend, SDKs, CLI, Console):** Overlapping writes return `409 OVERLAPS_STATIC_SOURCE` unless `acknowledge_overlap: true`, and `UserProviderView` surfaces `shadowed_by` across `List`/`Get`/`Put`/`Verify` (`internal/api/user_identity_providers_test.go`); CLI `member_source.go` fails closed on shadowed providers | H17 |

### Console (PR #29 files): resolved in Wave 6

| Finding | Before (4 Dec) | Implemented in Wave 6 (`console/src/`) & hermetic test evidence |
| --- | --- | --- |
| Run action idempotency | A new `Idempotency-Key` per click (`console/src/api/client.ts`) | One per-intent `Idempotency-Key` persisted across transient retries and cleared on definitive answer (`client.ts`, `Runs.tsx`, `cohesion_6a_errors.test.tsx`, `cohesion_6a_pages.test.tsx`) |
| Revision conflict helpers | Four rules across `accessPoints.ts`, `toolAuth.ts`, `roleBindings.ts`, `budgets.ts`, editors | Unified `isRevisionConflict` and `isRevisionRequired` from `@aiplex/sdk/transport` with shared `RevisionConflictNotice` across resource APIs including Tenants and Alerts (`cohesion_6a_errors.test.tsx`) |
| Error presentation | Every 403 read as a role problem; every usage 503 "not configured"; no request ID | `describeApiError` (`console/src/api/errors.ts`) keyed on server code, rendering correlation request ID and `Retry-After` (`ErrorNotice`, `UsageError`, `cohesion_6a_errors.test.tsx`) |
| Overview and usage headlines | First page summed; `null` as 0; truncation ignored; "Complete" without evidence (`Overview.tsx`, `UsageSummaryTable.tsx`, `LedgerCosts.tsx`) | `null` kept unknown, truncation surfaced via `UsageTruncationNotice`, partial totals marked as lower bounds (`cohesion_6a_pages.test.tsx`) |
| Usage records empty page | "No requests match" with a cursor (`Usage.tsx`) | Explains early scan stop and offers `Older` continuation button (`Usage.tsx`, `cohesion_6a_pages.test.tsx`) |
| Dashboard mixes reported and managed | `usageSummary` without a source filter | Requests `source=managed` separately from advisory reported usage and renders exact H3 `daily_cost` + `delegations_recorded_total` (`Dashboard.tsx`, `cohesion_6a_pages.test.tsx`) |
| Tenant form | `default_budget_usd` sent as a number; tags dropped on edit; isolation/suspension shown as enforced | Exact decimal string, stored tags & unmodeled fields preserved, recorded-only fields labeled, `412` conflict handled (`Tenants.tsx`, `cohesion_6a_pages.test.tsx`) |
| Price and route editors | Dropped `service_tier`, tiers, unlisted meters, rate limits, cache TTL (`UsagePrices.tsx`, `LLMPlex.tsx`) | Draft edits preserve unmodeled fields, exact `max_daily_cost`, and warning-only route threshold notices (`UsagePrices.tsx`, `LLMPlex.tsx`, `cohesion_6a_errors.test.tsx`, `cohesion_6a_pages.test.tsx`) |
| Run states | `run.completed` styled green while run status is `terminal` | Follows `naming.md` states (non-green `terminal`, H4 `{scanned, truncated, next_cursor}`, H13 exact `budget_charged`, `Runs.tsx`, `cohesion_6a_pages.test.tsx`) |
| Reported history provenance | Delegations and invocations green with no reporter | Shows `reported` qualifier, `reported_by`, H15 `updated_by`/`updated_at`, H9 `unknown` badge, and H8 cursor paging (`A2APlex.tsx`, `SkillsPlex.tsx`, `cohesion_6a_pages.test.tsx`) |
| Cached cost | `basis: cached` shown as unknown | Renders `cached` explicitly without zeroing counts (`LedgerCosts.tsx`, `cohesion_6a_errors.test.tsx`) |
| Identity card | Principal ID labeled "Email"; no tenant, actor or OAuth client | Separate Principal, Email, Actor, OAuth client, Tenant, and H14 `tenant_unresolved_reason` + `groups_known` rows (`YourAccess.tsx`, `cohesion_6a_pages.test.tsx`) |

### Contested CLI and server files: resolved in Wave 5

| Finding | File | Implemented in Wave 5 & hermetic test evidence |
| --- | --- | --- |
| `llm usage` dropped `next_cursor` and treated an empty page as no match | `cmd/aiplex-cli/cmd_llm.go` | Returns structured page object in JSON and prints continuation on empty paged scans (`cmd_llm_usage_test.go`) |
| `llm routes` printed route budget as `$N/day` | `cmd/aiplex-cli/cmd_llm.go` | Displays exact value labeled `"reporting threshold (warning only)"` |
| Run charges rounded to cents and called budget spend | `cmd/aiplex-cli/cmd_runs.go` | Prefers exact H13 `budget_charged` decimal and labels Tape-reported charges accurately (`cmd_runs_test.go`) |
| `runs list --has-unknown` "0 run(s)" | `cmd/aiplex-cli/cmd_runs.go` | Uses H4 `{runs, scanned, truncated, next_cursor}` with `--cursor` and clear scanned/truncated notes (`cmd_runs_test.go`) |
| Backfill and `batches --all` loops | `cmd_usage_backfill.go`, `cmd_llm_surfaces.go`, `pager.go` | Shared cursor pager with cycle detection, partial totals, and resume cursor (`pager_test.go`) |
| MCP `list_access_points` could not continue | `internal/mcpserve/tools.go`, `tools_planes.go` | Adds `cursor` / `limit` pagination and non-operator caller-scoped fallback (`server_test.go`) |
| Tool calls bounded by a hidden 30-second client timeout | `sdk/aiplex/tool_connection_auth.go`, `cmd_mcp.go` | Honors caller context and `--timeout`, sends `X-Client-Request-Id` (`cmd_tool_call_test.go`) |
| `mcp connections add --update` and `iam role-bindings apply` printed "Updated" | `cmd_mcp.go`, `cmd_iam.go` | Prints `"Replaced"` for full-spec replacement writes (`replace_wording_test.go`) |
| `mcp_serve` `whoami` tool description omitted tenant, actor and OAuth client | `internal/mcpserve/tools.go` | Expanded description (plus 27 total read-only tools and 3 snapshot resources in `tools.go`, `tools_planes.go`, `resources.go`, verified in `protocol_test.go`) |

## File ownership (historical 4 December split vs v0.4.0 integration)

| Owner (4 Dec baseline) | Files (reconciled on `feat/v0.4.0-bugbash-cohesion`) |
| --- | --- |
| Original consumer branch | `cmd/aiplex-cli`, `sdk/aiplex`, `sdk/python`, `sdk/typescript/src`, user-facing docs, `schemas/control-plane/testdata/` fixtures. |
| Previously contested (now resolved in Waves 4–6) | `cmd/aiplex-cli/cmd_llm.go`, `cmd_runs.go`, `cmd_usage_backfill.go`, `cmd_llm_surfaces.go`, `cmd_mcp.go`, `cmd_iam.go`; `internal/mcpserve/tools.go`; `sdk/aiplex/runs.go`, `tool_connection_auth.go`; `console/src`. |
| Shared contracts (updated in Wave 4) | `schemas/control-plane/openapi.json` and its generator, `internal/models`, `pkg/errorcode`, `sdk/typescript/src/generated`. |
| Backend owner (Waves 1–3) | `internal/api`, `internal/auth`, `internal/registry`, `pkg/quotaplex`, accounting and execution packages, `cmd/aiplex-api`, `policies/`. |

## Handoffs to the backend owner (historical proposals & v0.4.0 resolution)

Each item below records the original 4 December proposal together with what landed across Waves 1–6 (9 December 2026).

### H1. Revision refusals: make `code` the discriminator, keep the statuses — resolved

- **Original finding.** Stale revision returned `409 REVISION_CONFLICT` on resource-store routes (`internal/api/connected.go`,
  `budgets.go`, `clients.go`, `user_identity_providers.go`) and `412 REVISION_CONFLICT` on configuration, tenant and
  alert-webhook routes (`configuration.go`, `tenants.go`, `alerts_api.go`). Missing revision returned `428` with
  `REVISION_REQUIRED` or `PRECONDITION_REQUIRED`.
- **Implemented contract & evidence.** `code` is the discriminator (`REVISION_CONFLICT`, `REVISION_REQUIRED` / `PRECONDITION_REQUIRED`), with existing statuses kept. `internal/api/error_contract_test.go` drives the real API handlers against `schemas/control-plane/testdata/errors.json` alongside Go (`sdk/aiplex`), Python (`sdk/python/tests/test_control_plane_contract.py`), and TypeScript (`sdk/typescript/test/control-plane-contract.test.ts`), and Console uses `@aiplex/sdk/transport` `isRevisionConflict` / `isRevisionRequired` (`cohesion_6a_errors.test.tsx`).

### H2. Dispatch responses: never present a relayed request ID as AIPlex's — resolved

- **Original finding.** `POST /api/v1/a2a/connections/{id}/invoke` copied the agent runtime's `X-Request-Id` over AIPlex's, while `X-Aiplex-Request-Id` was set only under `/ap/`.
- **Implemented contract & evidence.** `internal/api/access_point_headers.go` (`ensureDispatchResponseWriter`) and `internal/api/connected.go` emit `X-Aiplex-Request-Id` on every managed dispatch response and relay any upstream `X-Request-Id` as `X-Upstream-Request-Id` without replacing AIPlex's ID (`TestH2DispatchHeadersOnInvokeAgentAndNativePaths`). SDKs (`sdk/aiplex`, `sdk/python`, `sdk/typescript`) and CLI `a2a invoke` surface both request IDs.

### H3. Dashboard stats: unknown, all-time and partial values — resolved

- **Original finding.** `internal/api/dashboard.go` returned zeros without a ledger, exposed all-time `CountDelegations` under `a2a_delegations_24h`, converted float USD sums in `daily_cost_usd`, dropped truncation, and `internal/api/sse.go` sent zeros on store errors.
- **Implemented contract & evidence.** `daily_cost_usd`, `daily_cost`, `daily_tokens`, and `daily_requests` are `null` when unavailable; `delegations_recorded_total` is added (`a2a_delegations_24h` kept as deprecated alias); `daily_cost` returns exact per-currency, per-basis `CostTotal` rows (`daily_cost_usd` deprecated); `daily_usage_truncated` is surfaced; and SSE emits `null` on store failure (`TestH3AndH13DashboardAndRunsAndLLMExactCosts`). Console `Dashboard.tsx` queries `source=managed` separately and renders exact `daily_cost` (`cohesion_6a_pages.test.tsx`).

### H4. Runs filters apply after the store's cap — resolved

- **Original finding.** `internal/api/runs.go` applied `has_unknown_effects` and `has_obligations` after reading `limit` runs with no partial marker.
- **Implemented contract & evidence.** `GET /api/v1/runs` scans up to `1000` visible runs before filtering, caps `limit` at `1000`, supports `cursor`, and returns `{runs, scanned, truncated, next_cursor}` (`TestH4RunsPreCapFilterAndCursorPagination`). SDKs, `aiplex runs list`, and Console `Runs.tsx` surface `scanned`, `truncated`, and `next_cursor` (`sdk/aiplex/wave4_fixes_test.go`, `cmd_runs_test.go`, `cohesion_6a_pages.test.tsx`).

### H5. Audit log: fail closed when unconfigured; export trailer — resolved

- **Original finding.** `internal/api/audit_api.go` returned `200` empty when `Store == nil`, and NDJSON export truncated silently at 10,000 events (`pkg/audit/audit.go`).
- **Implemented contract & evidence.** Backend (v0.3.1) fails closed with `503 AUDIT_UNAVAILABLE` and terminates NDJSON exports with `ExportTrailer` (`complete` | `truncated` | `error` with `next_cursor`). Wave 4/5/6 wired OpenAPI & SDKs, `aiplex audit list|export` + `list_audit_events` MCP tool, and Console `AuditLog.tsx` (`cmd_audit_test.go`, `cohesion_6a_pages.test.tsx`).

### H6. Overview subjects: truncated usage, `last_seen_state`, and withheld ledger notes — resolved

- **Original finding.** `internal/api/overview_subjects.go` emitted zero-filled roll-ups for ungrouped subjects after truncated scans, overloaded `last_seen: null`, and reported withheld usage as unconfigured.
- **Implemented contract & evidence.** `usage` stays `null` for ungrouped subjects when `scan.Truncated` is true, `last_seen_state` (`seen` | `not_found` | `unknown`) disambiguates `last_seen`, and `h.ledgerUnavailableNote()` distinguishes unconfigured vs withheld ledgers (`TestB16OverviewSubjectsChecksListAgentsErrorAndH6States`). Surfaced in SDKs and `aiplex who`.

### H7. Tenant directory counts on a store error — resolved (PR #33)

- **Original finding.** `countKind` in `internal/api/tenants.go` returned 0 when a resource count failed; `usage_24h` omitted completeness information.
- **Implemented contract.** Directory, count, usage and audit read failures return `503 TENANT_UNAVAILABLE`; incomplete or truncated 24-hour usage summaries refuse cleanly; successful PUT with failed detail projection returns `503 TENANT_VIEW_UNAVAILABLE` and the committed ETag (`internal/api/tenant_read_test.go`, [tenant authority](tenant-authority.md)).

### H8. Delegations and policy denials cursor pagination — resolved

- **Original finding.** Both lists returned only the newest 50 to 1000 rows with no `next_cursor`.
- **Implemented contract & evidence.** `GET /api/v1/a2a/delegations` (`internal/api/a2a.go`) and `GET /api/v1/dashboard/denials` / `/api/v1/policy-denials` (`internal/api/dashboard.go`) accept `cursor`: omitting `cursor` preserves the bare array with `X-Next-Cursor` header, while passing `cursor` returns `{delegations|denials, next_cursor}` (`TestH8CursorPaginationDelegationsAndDenials`). Supported across SDKs (`ListDelegationsPage`, `ListPolicyDenialsPage`), CLI (`cmd_a2a.go`, `cmd_list.go`), MCP (`list_delegations`, `list_policy_denials`), and Console `A2APlex.tsx`.

### H9. Skill invocations with no status record `"unknown"` — resolved

- **Original finding.** `internal/api/skills.go` defaulted empty `status` to `"success"`.
- **Implemented contract & evidence.** `POST /api/v1/skills/invocations` records `"unknown"` server-side when `status` is omitted or `""`, while explicitly sending `"status": "unknown"` is refused with `400 INVALID_STATUS` (callers send `"success"` or `"failed"`, `TestH9SkillsDefaultStatusUnknownAndClientRejectsUnknown`). Updated across `docs-site/docs/api/skills.md`, SDKs, CLI `aiplex skills record`, and Console `SkillsPlex.tsx` (`cohesion_6a_pages.test.tsx`).

### H10. Readiness and health probes — resolved

- **Original finding.** `internal/deploy/engine.go:419` set `running` right after apply, and `internal/api/integrations_api.go` probes reported `otel` and `iap` healthy unconditionally.
- **Implemented contract & evidence.** `SubsystemProbe` (`internal/api/integrations_api.go`) adds `status`, and `internal/apiserver/server.go` reports `Status: "not_checked"`, `Healthy: false` ("connectivity not probed" / "edge assertion not probed") for `otel` and `iap`. `models.Instance` adds `Readiness *InstanceReadiness` (`"not_checked"`, `"ready"`, `"not_ready"`), `internal/deploy/engine.go` runs `ReadinessProber` (`internal/deploy/k8s.go`, `k8s_live.go`) to probe live workload readiness before reporting `"ready"` (`readiness_test.go`), `Undeploy` transitions terminated instances to `"not_ready"`, and `console/src/pages/InstanceDetail.tsx` (`instance_readiness.test.tsx`) plus `Platform.tsx` distinguish `"not_checked"`, `"ready"`, and `"not_ready"`.

### H11. Agent selectors require canonical principal IDs — resolved

- **Original finding.** `subjects.agents` and budget `members.agents` accepted arbitrary strings while runtime admission compared canonical principal IDs and overview matched client/SPIFFE aliases.
- **Implemented contract & evidence.** New/changed access points (`internal/api/access_point.go`) and budgets (`pkg/budgets`) refuse non-canonical agent selectors (`subjects/agents/...`, `members/agents/...`); existing stored legacy entries remain readable and report `"never matches"` in overview (`internal/api/overview_subjects.go`), which reuses the canonical runtime matcher (`TestH11CanonicalAgentSelectorsRefusedAndLegacyOverviewNeverMatches`). Console `AccessPoints.tsx` surfaces H11 warnings (`cohesion_6b_pages.test.tsx`).

### H12. Per-tenant `live_authentication` and `reported_attributes` — resolved

- **Original finding.** `live_authentication` came from a global flag, and `usage_reported.go` stored reported body `user_id`/`agent_id` in verified `principal_id`/`actor_id`.
- **Implemented contract & evidence.** `internal/api/user_identity_providers.go` and `agent_federation.go` evaluate `live_authentication` per tenant via `LiveForTenant`, and `internal/api/usage_reported.go` places body-supplied IDs in `reported_attributes` (`TestH12PerTenantLiveAuthenticationAndReportedUsageAttributes`). Console `UserIdentity.tsx` surfaces H12 state (`cohesion_6b_pages.test.tsx`).

### H13. Money as exact decimal structures alongside deprecated floats — resolved

- **Original finding.** `daily_cost_usd`, `budget_usd_charged`, route `max_daily_cost_usd`/`max_monthly_cost_usd`, and `cost_usd`/`total_cost_usd` used `float64`, conflating unknown with `0`.
- **Implemented contract & evidence.** Exact `Cost` / `CostTotal` siblings (`daily_cost`, `budget_charged`, `max_daily_cost`, `max_monthly_cost`, `total_cost`, `cost`) keep unknown as `null` while deprecated floats remain for compatibility (`TestH3AndH13DashboardAndRunsAndLLMExactCosts`, `TestH13LLMExactCostAndSanitized500Errors`). Consumed across SDKs, `cmd_runs.go`, `cmd_llm.go`, `Runs.tsx`, `LLMPlex.tsx`, and `Marketplace.tsx`.

### H14. whoami: unresolved tenant reason, `groups_known`, and `token_expires_at` — resolved

- **Original finding.** `internal/api/iam.go` omitted `tenant_id` without a reason, presented unknown groups as `[]`, and lacked a server-verified `token_expires_at` (with `tenancy_mode` omission already fixed in PR #33).
- **Implemented contract & evidence.** `GET /api/v1/iam/whoami` now returns `tenant_unresolved_reason` (`ambiguous_grants` | `no_binding`), `identity.groups_known`, and `token_expires_at` from verified token evidence (`TestH14WhoAmIUnresolvedReasonGroupsKnownAndExpiry`). Surfaced in Go/Python/TS SDKs, `aiplex whoami`, `aiplex doctor`, and Console `YourAccess.tsx` (`cohesion_6a_pages.test.tsx`).

### H15. Reported history attribution and descriptive shared-agent references — resolved

- **Original finding.** `PATCH /api/v1/a2a/delegations/{id}` recorded no updater, and `SharedAgent` `tool_refs`/`subagent_refs` appeared executable.
- **Implemented contract & evidence.** `internal/api/a2a.go` clears spoofed `updated_by`/`updated_at` on `POST`, rejects unknown fields like `updated_by` on `PATCH`, and stamps `updated_by` from verified `reportedBy(r)` + `updated_at` (`TestB16RunsLimitCapAndSanitizedErrorsAndA2ASkewClamp`). SDKs, `cmd_a2a.go`, and `A2APlex.tsx` display `updated_by`/`updated_at` and label `tool_refs`/`subagent_refs` as declared/descriptive.

### H16. One tenant resolver; tenant scope of OAuth agent registrations — resolved

- **Original finding & PR #33.** Tenant selection across connected execution, run history, and administration uses one immutable `auth.TenantPolicy` ([tenant authority](tenant-authority.md)), while OAuth agent registrations (`/api/v1/agents`) remained deployment-wide.
- **Implemented contract & evidence (v0.4.1).** `models.Agent` adds optional `TenantID` (`internal/models/agent.go`), `/api/v1/agents` routes and `identities`/`verify` routes enforce tenant policy (`internal/apiserver/route_policy.go`), legacy empty-`TenantID` agents stay visible only when `tenant == homeTenant` (`VisibleToTenant`), and `FederationHandler`, `AuthHandler`, `OverviewHandler`, and `WIFValidator.SyncUserScopes` enforce tenant-scoped agent visibility fail-closed (`agents_tenant_test.go`, `wif_agent_tenant_test.go`).

### H17. User identity provider shadowed by a static identity source — resolved

- **Original finding.** Creating or inspecting a user identity provider whose issuer/audience overlapped a static identity source did not warn or fail closed, causing wrong `principal_pool` derivation (`--group-provider`).
- **Implemented contract & evidence.** `internal/api/user_identity_providers.go` refuses overlapping writes with `409 OVERLAPS_STATIC_SOURCE` unless `acknowledge_overlap: true`, and `UserProviderView` sets `shadowed_by` (`issuer`, `audience`, `pool_id`) on `List`, `Get`, acknowledged `Put`, and `Verify` (with `valid: false` on verify; `internal/api/user_identity_providers_test.go`). `cmd/aiplex-cli/member_source.go` fails closed on shadowed providers, and Console `UserIdentity.tsx` renders overlap conflicts and `shadowed_by` warnings (`cohesion_6b_pages.test.tsx`).


## Compatibility

- No flag, command, route, wire field or `-o json` output was removed or renamed.
- `aiplex a2a delegate` is hidden from help and prints a note on stderr; it records exactly as before.
  `aiplex resources put` and the positional `<file> <revision>` form print a note on stderr.
- The Python `is_revision_conflict` and TypeScript `isRevisionConflict` no longer match a 409 that is
  not a revision conflict (`QUOTAPLEX_REQUIRED`, `BUDGET_HAS_CHILDREN`, `ROUTE_IN_USE`), and now match
  a 412 `REVISION_CONFLICT`. Callers that retried on any 409 retried changes that cannot succeed.
- The Go `ListAccessPoints` and the Python and TypeScript equivalents refuse caller views by name; they
  returned empty records (Go) or failed with a parse error (Python, TypeScript).
- Human-readable output changed where it overstated: "never" is "not found", "Updated" is "Replaced"
  for full-specification writes, "LLM Cost" is managed cost across planes, "invoked" is "recorded",
  `aiplex whoami` prints Principal, Actor, OAuth client and Tenant lines instead of "Identity", the delegation tables
  gain a `REPORTED BY` column, and `aiplex doctor` says "recorded expiry". Scripts that parse human output need
  updating; `-o json` is unchanged except where noted.
- `aiplex whoami --server -o json` now prints every field the API returned (it re-encoded a struct that dropped
  the tenant and actor fields), and `-o yaml` uses the JSON field names instead of Go field names.
- The Python and TypeScript identity models gain optional fields; the Go `Identity` and `IdentityAccess` keep
  unmodeled fields in `Extra`. Positional construction of the Python dataclasses still works.
- `access-points apply -f`, `budgets update -f` and `budgets create --update` given a record file (the output of
  `get -o yaml` or `-o json`) now write at the file's revision: if the record changed after it was read, the write
  is refused (exit 5) where it used to overwrite. A bare specification is still written at the revision read just
  before the write. Delete the `revision` line to apply a record exported from another deployment. Budget record
  files were refused before and are now accepted.
- `agents user-scopes set` without `--expected-revision` prints the grants it removes and adds on stderr before
  writing; its requests are unchanged.
- `budgets create`, `budgets update`, `budgets preview` and `access-points create` gain `--group-provider`. Without it,
  members are resolved against your own identity provider as before, and human output adds one line naming that
  provider and pool. Budget member errors name `--user` instead of `--allow-users`.
- The credentials file records a token's own expiry instead of 24 hours. Tokens stored by an earlier CLI keep their
  recorded expiry until the next sign-in or refresh.

## Remaining gaps (post-v0.4.0 Waves 1–6)

- **Resolved in Waves 3–6.** Backend handoffs `H1–H4`, `H6`, `H8–H15`, and `H17` (alongside earlier `H5` and `H7`), OpenAPI/SDK parity (`Go`, `Python`, `TypeScript`), all contested CLI/MCP items, delegated-caller details in `aiplex doctor` and `describeCaller` (`cmd/aiplex-cli/errors.go`), and the Console findings (`console/src/`) are now implemented and covered by hermetic unit, `-race`, contract, Vitest, and Pytest suites.
- **H16 OAuth agent registrations.** `/api/v1/agents` (`registry.AgentStore`) remains deployment-wide rather than tenant-scoped; any registration tenant migration remains a separate backend/storage design change.
- **H10 instance readiness probes.** `internal/apiserver/server.go` reports `status: "not_checked"` on unprobed `otel`/`iap` subsystems and `models.Instance` carries `Readiness *InstanceReadiness`, while `internal/deploy/engine.go` still sets `StatusRunning` on deploy without executing a live workload readiness probe (and `console/src/pages/Platform.tsx` maps `healthy: false` probes to `degraded` unless `status === "not_checked"` is handled explicitly).
- **Usage filter spellings.** `aiplex usage --user`, `--agent` and `--client` document which identity they match (`principal_id`, `actor_id`, `client_id`); `--principal`, `--actor` and `--oauth-client` flag aliases are not added (while `--by` accepts `principal_id`, `actor_id`, `client_id`).
- **Not validated against live production deployments.** Wave 1–6 verification is hermetic (mock/stub servers, `schemas/control-plane/testdata/errors.json`, `tools/controlplanecontract`, `aiplex dev`, Vitest, Pytest, Cargo, and local CI emulator/container suites). Live managed PostgreSQL/Firestore, live cloud IdPs, live Envoy `ext_proc`/SWP fleets, and live provider endpoints remain unvalidated.
