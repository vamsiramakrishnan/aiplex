# Consumer cohesion: 4 December 2026

The original audit used PR #32 (`improve/enforced-inspection-2026-12-04`) at
`6bd28bc281a33861f70b58badaaee0169aff4c21`. The consumer integration also includes
PR #33's published [tenant-authority behavior](tenant-authority.md). It changes how the CLI, the three SDKs and the
documentation consume the API's existing contracts: refusals, revisions, lists, units, states and
names. It does not change the server, the authorization model, quota, persistence or the Console.
The original backend proposals below are historical findings against that audit baseline;
the status notes on H7, H14 and H16 distinguish what PR #33 resolved from work still proposed.

The integration preserves the existing symbolic tenant/authority error code from MCP response
headers when the JSON-RPC body carries a numeric protocol code. Oversized Python `Retry-After`
metadata is ignored without replacing the API refusal. CLI recovery distinguishes missing or
mismatched tenant admission from authority that changed after admission; it does not assume
that granting a role fixes either case. No new wire fields or error codes are introduced.

The Console is excluded because PR #29 (the Console UX overhaul) rewrites most of `console/src`
and is not yet reconciled with this stack. Its findings are listed as proposals.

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

| Finding | Stage | Current (source) | Impact | Proposed | Handoff |
| --- | --- | --- | --- | --- | --- |
| Two statuses for a stale revision | configure | 409 on resources, 412 on configuration, tenants, webhooks; two 428 codes | Clients key on status | Code is the discriminator; statuses kept; a handler test against the shared fixture | H1 |
| Relayed request ID | measure | Invoke copies the runtime's `X-Request-Id` (`internal/api/connected.go`) | The wrong ID is quoted to support | `X-Aiplex-Request-Id` on dispatch; upstream as `X-Upstream-Request-Id` | H2 |
| Dashboard stats | measure | Zeros without a ledger; all-time count as 24h; float USD; SSE zeros on store errors (`dashboard.go`, `sse.go`) | Unknown and partial read as known | `null`, exact per-basis totals, an all-time field, truncation flag | H3 |
| Run filters after the cap | dispatch | `has_unknown_effects` filtered after `limit` (`runs.go`) | "No runs" proves nothing | Filter before the limit or mark the page partial | H4 |
| Audit store absent or truncated | cross-cutting | Originally 200 with no events and silent 10,000-row stop (`audit_api.go`); backend resolved in v0.3.1 | Unavailable reads as empty | Implemented (backend): `503 AUDIT_UNAVAILABLE` when store is nil or first page fails; NDJSON export ends with `{"export_status":"complete"\|"truncated"\|"error",...}` trailer (`pkg/audit/audit.go`, `internal/api/audit_api.go`) | H5 (backend resolved) |
| Overview subjects | measure | Zero usage after a truncated scan; `last_seen` null means three things; withheld usage reported as unconfigured | Consumers cannot tell unknown from zero | `usage: null`, `last_seen_state`, the right note | H6 |
| Tenant directory counts | measure | Originally 0 on a store error (`tenants.go`); resolved in PR #33 | Unreadable must not read as none | Implemented: fail-closed 503, including incomplete usage summaries; no nullable-count DTO added | H7, resolved |
| No cursor on delegations and denials | cross-cutting | Newest 50 to 1000 only | Older history unreachable | `cursor` and `next_cursor` | H8 |
| Empty skill-invocation status | measure | Defaults to `success` (`skills.go`) | Unobserved success | `unknown` or 400 after a warning release | H9 |
| Readiness and probe health asserted | configure | `running` set after apply; otel and IAP probes always healthy | Registration read as readiness | A probe-set ready state; `not_checked` | H10 |
| Agent selectors | admit | Any string accepted; overview matches aliases that admission ignores | Selectors that never match look valid | Refuse non-canonical selectors; one matcher | H11 |
| Live authentication and reported identity | authenticate | `live_authentication` global; reported body IDs stored as verified IDs | Overstated verification | Per-tenant flag; body IDs in `reported_attributes` | H12 |
| Float money fields | cross-cutting | `budget_usd_charged`, `daily_cost_usd`, route budget limits | Rounding and unknown-as-zero | Exact siblings; floats deprecated | H3, H13 |
| whoami omits reasons | authenticate | Tenant reason and group-known state remain absent; PR #33 no longer reports `tenancy_mode` as `single` on a store error | Missing evidence remains unknown | Mode omission implemented; reason/group-known/verified-expiry fields remain proposals | H14, partly resolved |
| Reported history attribution | measure | `PATCH` on a delegation records no updater; shared-agent references never read at invocation (`a2a.go`, `pkg/agentplex`) | A completion looks like the reporter's | `updated_by` and `updated_at`; references documented as descriptive | H15 |
| Two tenant resolvers; deployment-wide agent registrations | authorize | PR #33 unified tenant selection; `/api/v1/agents` registrations remain deployment-wide | Resolver disagreement fixed; registration scope is a separate design decision | Shared policy implemented; any registration tenant migration remains proposed | H16, partly resolved |

### Console (PR #29 files): proposals for the Console owner

| Finding | Current (source) | Proposed |
| --- | --- | --- |
| Run action idempotency | A new `Idempotency-Key` per click (`console/src/api/client.ts`) | One key per intent, kept until a definitive answer, or no header (the server hashes the body) |
| Revision conflict helpers | Four rules across `accessPoints.ts`, `toolAuth.ts`, `roleBindings.ts`, `budgets.ts`, editors | Use `isRevisionConflict` and `isRevisionRequired` from `@aiplex/sdk/transport`; one "nothing was saved; load latest" notice; Tenants and Alerts get it |
| Error presentation | Every 403 is a role problem; every usage 503 "not configured"; no request ID | A `describeApiError` helper keyed on code; show the request ID and `Retry-After` |
| Overview and usage headlines | First page summed; `null` as 0; truncation ignored; "Complete" without evidence (`Overview.tsx`, `UsageSummaryTable.tsx`, `LedgerCosts.tsx`) | Known, lower bound or unknown; the shared truncation notice |
| Usage records empty page | "No requests match" with a cursor (`Usage.tsx`) | Say the scan stopped and offer Older |
| Dashboard mixes reported and managed | `usageSummary` without a source filter | `source=managed`, reported shown separately |
| Tenant form | `default_budget_usd` sent as a number (the API rejects it); tags dropped on edit; isolation tier and suspension shown as enforced | Exact decimal string; spread the stored spec; label recorded-only fields (coordinate with the backend owner's tenant suspension work) |
| Price and route editors | Drop `service_tier`, tiers, unlisted meters, rate limits, cache TTL (`UsagePrices.tsx`, `LLMPlex.tsx`) | Edit a draft over the stored record |
| Run states | `run.completed` styled green while the run is `terminal`, whose outcome is unknown (`Runs.tsx`) | Follow `naming.md` states; unknown stays unknown |
| Reported history provenance | Delegations and invocations green with no reporter | Reported qualifier and `reported_by` |
| Cached cost | `basis: cached` shown as unknown | Show cached as cached, as the SDK does |
| Identity card | Principal ID labeled "Email"; no tenant, actor or OAuth client | Separate rows, as `aiplex whoami` now prints |

### Contested CLI and server files: proposals

| Finding | File | Proposed |
| --- | --- | --- |
| `llm usage` drops `next_cursor` and treats an empty page as no match | `cmd/aiplex-cli/cmd_llm.go` | Match `usage records`: page object in JSON, continuation on an empty page |
| `llm routes` prints the route budget as `$N/day` | `cmd/aiplex-cli/cmd_llm.go` | "reporting threshold (warning only)" with the exact value |
| Run charges rounded to cents and called budget spend | `cmd/aiplex-cli/cmd_runs.go` | Exact decimal; "reported by Tape, not QuotaPlex settlement" |
| `runs list --has-unknown` "0 run(s)" | `cmd/aiplex-cli/cmd_runs.go` | "among the N most recent runs" until H4 lands |
| Backfill and `batches --all` loops | `cmd_usage_backfill.go`, `cmd_llm_surfaces.go` | Shared pager with cycle detection; print partial totals and the resume cursor |
| MCP `list_access_points` cannot continue | `internal/mcpserve/tools.go` | A `cursor` argument; caller-scoped pages |
| Tool calls bounded by a hidden 30-second client timeout | `sdk/aiplex/tool_connection_auth.go`, `cmd_mcp.go` | Bound by context and `--timeout`; send a client request ID |
| `mcp connections add --update` and `iam role-bindings apply` print "Updated" | `cmd_mcp.go`, `cmd_iam.go` | "Replaced" once the role-binding merge semantics are confirmed |
| `mcp_serve` whoami tool description omits tenant, actor and OAuth client (the tool already returns them) | `internal/mcpserve/tools.go` | Extend the description string |

## File ownership

| Owner | Files |
| --- | --- |
| This branch | `cmd/aiplex-cli` (except the contested files below), `sdk/aiplex` (except `runs.go` and `tool_connection_auth.go`), `sdk/python`, `sdk/typescript/src` (not `generated/`), user-facing docs, `schemas/control-plane/testdata/` fixtures. |
| Contested: changed by PR #29, left as they are here | `cmd/aiplex-cli/cmd_llm.go`, `cmd_runs.go`, `cmd_usage_backfill.go`, `cmd_llm_surfaces.go`, `cmd_mcp.go`, `cmd_iam.go`, `cmd_console.go`; `internal/mcpserve/tools.go`; `sdk/aiplex/runs.go`, `tool_connection_auth.go`; all of `console/src`. |
| Shared: proposals only | `schemas/control-plane/openapi.json` and its generator, `internal/models`, `pkg/errorcode` codes, `sdk/typescript/src/generated`. |
| Backend owner | `internal/api`, `internal/auth`, `internal/registry`, `pkg/quotaplex`, accounting and execution packages, `cmd/aiplex-api`, `policies/`. |

## Handoffs to the backend owner

Each item is a proposal. Nothing here changes a backend file in this branch. A new code or field named
below is provisional until a reviewable backend commit adds it; the consumers fall back to today's
behavior when it is absent.

### H1. Revision refusals: make `code` the discriminator, keep the statuses

- **Finding.** A stale revision is `409 REVISION_CONFLICT` on resource-store routes (`internal/api/connected.go`,
  `budgets.go`, `clients.go`, `user_identity_providers.go`) and `412 REVISION_CONFLICT` on configuration, tenant and
  alert-webhook routes (`configuration.go`, `tenants.go`, `alerts_api.go`). A missing revision is `428` with
  `REVISION_REQUIRED` (budgets, clients, connected, agent federation) or `PRECONDITION_REQUIRED` (configuration,
  tenants).
- **Proposed contract.** Document `code` as the discriminator; keep every existing status (no compatibility impact).
  `REVISION_REQUIRED` and `PRECONDITION_REQUIRED` are synonyms. New routes use `409 REVISION_CONFLICT` and
  `428 REVISION_REQUIRED`.
- **Files.** Consumers (done here): `sdk/aiplex/errors.go`, `sdk/python/src/aiplex/errors.py`,
  `sdk/typescript/src/errors.ts`, `cmd/aiplex-cli/errors.go`, `schemas/control-plane/testdata/errors.json`.
  Backend: a test in `internal/api` that drives the real handlers into each refusal the fixture lists and asserts
  status, code and headers, so the fixture cannot drift from the server.
- **Tests.** The fixture is read by the Go, Python and TypeScript SDK tests in this branch; the proposed backend test
  reads the same file.
- **Open.** Whether to converge the 428 codes on one spelling in a later major version.

### H2. Dispatch responses: never present a relayed request ID as AIPlex's

- **Finding.** `POST /api/v1/a2a/connections/{id}/invoke` copies the agent runtime's `X-Request-Id` over AIPlex's
  (`internal/api/connected.go:961`). `X-Aiplex-Request-Id` (the ledger's request ID) is set only under `/ap/`
  (`internal/api/middleware.go`). The CLI therefore shows a provider's ID as "Request ID".
- **Proposed contract.** Send `X-Aiplex-Request-Id` on every managed dispatch response; relay the upstream value as
  `X-Upstream-Request-Id`. Additive.
- **Files.** Backend: `internal/api/connected.go`, `internal/api/middleware.go`. Consumers already prefer
  `X-Aiplex-Request-Id` (Go, Python, TypeScript in this branch); the CLI's `a2a invoke -o json` would add
  `upstream_request_id` once the header exists.
- **Tests.** Handler test: an upstream that sends `X-Request-Id: up-1` yields `X-Aiplex-Request-Id` equal to the
  ledger record's `request_id` and `X-Upstream-Request-Id: up-1`.

### H3. Dashboard stats: unknown, all-time and partial values are presented as known 24-hour figures

- **Finding.** `internal/api/dashboard.go`: without a ledger the legacy path returns zeros; `a2a_delegations_24h`
  comes from `CountDelegations`, which has no window; `daily_cost_usd` adds settled and estimated USD and converts it
  to float64; truncation of the summary is dropped. `internal/api/sse.go` sends zeros when a store read fails.
- **Proposed contract.** (a) Without a ledger, `daily_*` are `null` (or `503 USAGE_UNAVAILABLE`). (b) Add
  `delegations_recorded_total`; keep `a2a_delegations_24h` as a deprecated alias with the same value, or make it a
  true 24-hour count and say so in the changelog. (c) Add exact per-currency, per-basis totals and
  `daily_usage_truncated`; deprecate `daily_cost_usd`. (d) SSE sends `null` for a field it could not read. All
  additive except (b) if the count changes meaning.
- **Files.** Backend: `internal/api/dashboard.go`, `internal/api/sse.go`, `internal/models/metrics.go`. Consumers:
  `cmd/aiplex-cli/cmd_status.go` and `cmd_tui.go` (this branch reads cost from the usage summary instead and labels
  the delegation count as all-time); the Console Dashboard (PR #29 files).
- **Tests.** Handler test seeding a delegation three days old; SSE test with a failing store; a ledger holding
  USD 4000 at scale 6 estimated and USD 1 at scale 2 settled gives `daily_cost` with both totals, exactly.
- **Open.** Whether to keep a USD-only float at all; whether `active_planes` (every plane with an instance of any
  status) keeps its name. The SDK `DashboardStats` needs pointer or slice fields so an older server reads as absent.

### H4. Runs filters apply after the store's cap

- **Finding.** `internal/api/runs.go:298` applies `has_unknown_effects` and `has_obligations` in memory after reading
  at most `limit` runs; nothing marks the result partial.
- **Proposed contract.** Apply the predicates in the store before the limit, or return
  `{runs, scanned, truncated, next_cursor}`. Consumers then stop saying "no runs".
- **Files.** Backend: `internal/api/runs.go`, `internal/registry/store.go`. Consumers: `cmd/aiplex-cli/cmd_runs.go`
  and `console/src/pages/Runs.tsx` (both PR #29 files).

### H5. Audit log: no store reads as an empty log; export truncates silently (backend resolved)

- **Finding.** Originally `internal/api/audit_api.go` answered `200` with no events when no store was configured, and the NDJSON export stopped at 10,000 events or on a store error with no marker (`pkg/audit/audit.go`).
- **Implemented backend contract (v0.3.1).** Both `List` and `Export` fail closed with `503 AUDIT_UNAVAILABLE` when `Store == nil` (or when page 1 fails in `Export`), and NDJSON export writes a trailing `{"export_status":"complete"|"truncated"|"error","events":N,"next_cursor":"...",...}` summary line (`ExportTrailer`).
- **Files.** Backend: `internal/api/audit_api.go`, `pkg/audit/audit.go`. Consumer follow-up: `console/src/pages/AuditLog.tsx`.

### H6. Overview subjects: zero usage after a truncated scan; `last_seen` null means three things; a withheld ledger reads as "not configured"

- **Finding.** `internal/api/overview_subjects.go` fills an empty roll-up for a subject with no group even when the
  scan was truncated; `last_seen` is null when never seen, on a lookup error, or past the 20-page bound
  (`internal/api/overview.go`); the subjects page's limitation says "The usage ledger is not configured" also when a
  deployer's usage is withheld (`overview_subjects.go`, the `else` branch after `scanSubjects`), although
  `ledgerUnavailableNote()` already distinguishes the two.
- **Proposed contract.** `usage: null` for such subjects when `scan.Truncated`; add `last_seen_state`
  (`seen | not_found | unknown`); use `ledgerUnavailableNote()` on the subjects page. Additive.
- **Files.** Backend: `internal/api/overview_subjects.go`, `overview.go`. Consumers: `aiplex who` already renders
  these cases honestly in this branch (`cmd/aiplex-cli/cmd_who.go`); SDK models gain the optional field.

### H7. Tenant directory counts on a store error — resolved by PR #33

- **Original finding.** `countKind` in `internal/api/tenants.go` returned 0 when a resource count failed;
  `usage_24h` omitted completeness information.
- **Implemented contract.** Directory, count, usage and audit read failures return 503 `TENANT_UNAVAILABLE`.
  Incomplete or truncated 24-hour usage summaries also refuse because the existing DTO cannot represent
  completeness. The proposed nullable-count fields were not added. Valid suspended tenants remain readable
  by authorized administrators.
- **Committed write with unavailable view.** A successful PUT followed by a failed detail projection returns
  503 `TENANT_VIEW_UNAVAILABLE` and the committed ETag. Reload before retrying; the mutation was not undone.
- **Evidence.** `internal/api/tenant_read_test.go` and [tenant authority](tenant-authority.md).

### H8. Delegations and policy denials have no cursor

- **Finding.** Both lists return the newest 50 (limit 1–1000) with no `next_cursor`.
- **Proposed contract.** Add `cursor` and `next_cursor` as the other ledgers do. Additive. The CLI in this branch
  says when a page is as long as its limit.

### H9. Skill invocations with no status are recorded as success

- **Finding.** `internal/api/skills.go:149` sets an empty status to `success`.
- **Proposed contract.** Option A (recommended): store `unknown` when status is absent; only the server writes it.
  Compatibility: collectors that omit status see `unknown` where they saw `success`; consumers that assume
  `{success, failed}` (Console colors, list filters, success-rate aggregates, `docs/naming.md`) must handle it; stored
  records stay as they are. Option B: after a deprecation release that marks defaulted records (a response field or
  header), refuse a missing status with `400`; this breaks every collector that omits it.
- **Files.** Backend: `internal/api/skills.go`, `internal/models` (status comment), `docs-site/docs/api/skills.md`.
  Consumers: the CLI already sends `--status` and warns when it is omitted (`cmd/aiplex-cli/cmd_skills.go`); its note
  wording changes with either option.
- **Tests.** Handler test: a report with no status is stored as `unknown` (A) or refused (B); an explicit empty string
  is treated the same way.

### H10. Readiness and health are asserted without a probe

- **Finding.** The deploy engine sets `running` right after apply (`internal/deploy/engine.go:419`); the integrations
  probes report otel and IAP healthy unconditionally (`internal/api/integrations_api.go`).
- **Proposed contract.** A separate `ready` state (or a `readiness` object) set only by a probe; probes that did not
  run report `not_checked`, not healthy.

### H11. Agent selectors accept any string; the overview matches aliases that admission ignores

- **Finding.** `subjects.agents` and budget `members.agents` are checked only for length and uniqueness
  (`internal/api/access_point.go`, `pkg/budgets`); runtime admission compares canonical principal IDs, while the
  overview reports a match through registry client IDs and SPIFFE aliases (`internal/api/overview_subjects.go`).
- **Proposed contract.** Refuse non-canonical agent selectors with a field error, and have the overview reuse the
  runtime matcher, reporting legacy entries as "never matches". Compatibility: stored legacy entries stay readable;
  writes that add new ones are refused.
- **Open.** This is an auth semantic and belongs to the backend owner; the CLI and Console will resolve registration
  IDs to principal IDs through `GET /api/v1/agents/{id}/identities` once the rule is settled.

### H12. `live_authentication` is true in tenants that never authenticate live; reported usage maps body IDs to verified fields

- **Finding.** `internal/api/user_identity_providers.go` and `agent_federation.go` return `live_authentication`
  from a global flag; `internal/api/usage_reported.go` stores a report body's `user_id` and `agent_id` as the ledger's
  `principal_id` and `actor_id`, which `docs/usage-ledger.md` defines as verified.
- **Proposed contract.** Report `live_authentication` for the request's tenant; move body IDs to
  `reported_attributes`.

### H13. Money as floating point

- **Finding.** `daily_cost_usd` (`internal/models/metrics.go:30`), a run's `budget_usd_charged`
  (`internal/models/execution.go:105`, summed as floats in `internal/api/runs.go:221`), the LLM route budget's
  `max_daily_cost_usd` and `max_monthly_cost_usd` and the legacy `cost_usd` / `total_cost_usd`
  (`internal/models/llm.go`) are `float64`. A run with no reported charge and one charged 0 both read `0`.
- **Proposed contract.** Exact siblings in the ledger's shape (`currency`, `amount` as a decimal integer string,
  `scale`, and `basis` where it applies); `null` when unknown. The float fields stay for one major version, marked
  deprecated. Additive.
- **Files.** Backend: those models and handlers, the OpenAPI boundary. Consumers: `cmd/aiplex-cli/cmd_runs.go` and
  `cmd_llm.go` (PR #29 files) print these as `$%.2f`; the Console run and route views.

### H14. whoami: say why a value is missing

- **Status.** Partly resolved by PR #33: `TenancyMode` returns empty when the directory cannot establish the
  mode, so whoami omits `tenancy_mode` instead of claiming `single`. Strict tenant-detail reads return 503.
- **Remaining finding.** `internal/api/iam.go` omits `tenant_id` without a reason when resolution fails;
  `nonNullAccess` still presents unknown groups as `[]`. Verified group checks in PR #33 do not add a public
  group-known field to this response.
- **Remaining proposed contract.** Optional `tenant_unresolved_reason` (`ambiguous_grants`, `no_binding`) when `tenant_id` is
  absent; optional `identity.groups_known`. Optionally
  `token_expires_at` from the verified token's `exp`, so `aiplex doctor` can show a verified expiry. All additive.
- **Files.** Backend: `internal/api/iam.go`, `internal/api/tenants.go`, `internal/models`. Consumers:
  `cmd/aiplex-cli/cmd_whoami.go` and `cmd_doctor.go`; the Go SDK keeps unknown fields in `Extra`, Python and
  TypeScript in `raw`, so nothing breaks before the consumers read them.
- **Remaining proposed tests.** Two tenant grants give no `tenant_id` and an explicit reason; a federated token
  without a groups claim gives `groups_known: false`. The directory-failure mode behavior is covered by PR #33.

### H15. Reported history: attribute every change; say what shared-agent references are

- **Finding.** A delegation's `reported_by` is set only by `POST /api/v1/a2a/delegations`; `PATCH` changes status,
  error and timing and records nobody (`internal/api/a2a.go`). A shared agent's `tool_refs` and `subagent_refs` are
  checked for shape (and cycles) but nothing reads them at invocation (`pkg/agentplex`).
- **Proposed contract.** `updated_by` and `updated_at`, set from the verified caller on every `PATCH` and never from
  the body; absent on old records means unknown. Document `tool_refs` and `subagent_refs` as descriptive in the API
  reference. Open: should a `PATCH` by someone other than the reporter be refused rather than only attributed?
- **Files.** Backend: `internal/models/a2a.go`, `internal/api/a2a.go`, the registry stores, the API reference.
  Consumers: `cmd/aiplex-cli/cmd_a2a.go` would print "Last updated by"; the CLI already labels references as declared.
- **Tests.** Principal A records, principal B patches; the record shows both. A body-supplied `updated_by` is ignored.

### H16. One tenant resolver; tenant scope of OAuth agent registrations

- **Status.** Tenant selection is resolved by PR #33. Connected execution, run history and administration use
  one immutable `auth.TenantPolicy`: exactly one effective tenant grant, then an operator-pinned workforce
  domain mapping, then the configured home tenant. Invalid or ambiguous explicit grants never fall through.
  `AIPLEX_REQUIRE_TENANT=0` no longer creates an all-tenant run view. See [tenant authority](tenant-authority.md)
  for the development and admission boundaries.
- **Remaining finding.** OAuth agent registrations (`/api/v1/agents`, `registry.AgentStore`) remain
  deployment-wide; the shared resolver did not add a tenant column or migrate those records.
- **Remaining proposed contract.** Decide whether registrations should become tenant resources. That requires
  a separate store, handler and migration change; no such change is implemented by this consumer PR.
- **Files.** `docs/naming.md` now describes the shared policy and the remaining deployment-wide registrations.
  Any registration-scope implementation belongs to the backend owner.


### H17. A user identity provider shadowed by a static identity source

- **Finding.** `GET /api/v1/identity/user-providers/{id}` reports `principal_pool` = `user-federation/<tenant>`
  (`internal/api/user_identity_providers.go`), and the handler says principal IDs are
  `CanonicalPrincipalID(issuer, principal_pool, subject)`. Statically configured identity sources always take
  precedence (`internal/auth/user_federation.go`, `FederationChain`; `internal/auth/wif.go`): a token a static
  source claims is never verified by the user provider. Creating a provider checks duplicates against other user
  providers (`SOURCE_ALREADY_CONFIGURED`) and overlaps with agent bindings (`acknowledge_overlap`), not against static
  sources. When a static source trusts the same issuer, that provider's users get the static source's pool, and the
  advertised `principal_pool` (and the group source `aiplex ... --group-provider` derives from it) is wrong.
- **Proposed contract.** Refuse a provider whose issuer and audience a static source already trusts, with a 409 like
  the agent-binding overlap; or report it on the provider (for example `shadowed_by: "static-source"`) and omit
  `principal_pool` while it is shadowed, so a consumer fails closed instead of deriving the wrong principal.
- **Files.** Backend: `internal/api/user_identity_providers.go`, `pkg/userfederation`, `internal/auth`. This branch:
  `cmd/aiplex-cli/member_source.go` would refuse `--group-provider` for a provider reported as shadowed.
- **Tests.** A provider created with a static source's issuer is refused (or reported shadowed); the e2e
  `tests/e2e/group_provider_test.go` admits a member of an unshadowed provider.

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

## Remaining gaps

- **Console.** Every Console finding above is a proposal: PR #29 rewrites those files. Once it merges, the
  Console should adopt the SDK's `isRevisionConflict` / `isRevisionRequired`, a code-keyed error presenter with the
  request ID, the shared truncation notice and the `naming.md` states, in that order of impact.
- **Contested CLI files.** The rows under "Contested CLI and server files" wait for PR #29 to merge, so the two
  changes do not conflict.
- **Usage filter spellings.** `aiplex usage --user`, `--agent` and `--client` now say which identity they match;
  canonical `--principal`, `--actor` and `--oauth-client` spellings, with the old ones kept as aliases, are not added.
- **Delegated callers in messages.** `aiplex doctor` ("Authenticated as") and the CLI's 403 explanation
  (`describeCaller` in `cmd/aiplex-cli/errors.go`) still name the principal only, not the delegated actor that
  `aiplex whoami` now prints.
- **Backend handoffs.** PR #33 resolved H7 and parts of H14 and H16 as described above. The remaining proposed
  fields and behaviors are not implemented by this consumer integration; clients use the published contracts.
- **Not validated against a deployed API.** Every change here is tested against stub APIs and, where noted in the
  commit, against `aiplex dev`.
