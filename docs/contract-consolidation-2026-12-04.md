# Contract and mechanism consolidation — 4 December 2026

This change is stacked on the runtime bugbash in PR #30, at
`0abe67c0faaca81fa14e987d1ebf3854faa5f48a`. It addresses the follow-up review of
duplicated contracts, custom infrastructure, and inconsistent vocabulary. The
Console changes concern data preservation, availability, terminology and status
semantics; the parallel visual overhaul remains separate.

## Changes and their boundaries

| Area | Change | Result |
| --- | --- | --- |
| Public contract | Generate a reviewed OpenAPI boundary from actual Go DTOs using `jsonschema-go`; generate TypeScript wire types with `openapi-typescript`. | Fourteen access-point, budget, usage and capability operations have stable operation IDs, role/tenant metadata, SDK method mappings and drift checks. |
| SDK persistence | Complete the current access-point and budget models, preserve extension fields and exact integers, and test fetched-spec edits through serialization and PUT. | Editing a display name cannot silently erase routing, cache, tool rules, hooks, selectors, trust settings or other saved policy. |
| Console transport | Share path validation, query construction, HTTP error handling, revision headers, lossless JSON and SSE parsing with the TypeScript SDK. | Browser session ownership stays in the Console; protocol and transport behavior has one implementation. |
| Console editors | Preserve model/tool/skill source fields and nested QoS extensions. Protect budget shapes the form cannot represent. | Unsupported configuration is visible and protected instead of silently replaced by a reduced form. |
| MCP server | Use the official Go MCP SDK for JSON-RPC, version negotiation, dispatch and cancellation. | AIPlex retains its read-only tools, secret scrubbing and explicit input/resource policies. |
| SQL migrations | Use embedded ordered Goose migrations with PostgreSQL advisory locking and a portable SQLite file lock. | Legacy data, configuration generations, tombstones and quota state survive the upgrade; concurrent startup and failed migrations are tested. |
| SQL queries | Maintain indexed projections from canonical usage JSON and use a sqlc pilot for resource lookup/paging. | Every supported usage predicate executes in SQL before decoding; generated accessors are exercised on both SQLite and PostgreSQL. |
| Pagination | Add bounded resource pages and a shared traversal primitive with explicit work budgets. | Empty pages with continuations, cycles, cancellation and incomplete summaries have consistent contracts. |
| Revision handling | Share strong revision parsing, explicit create-only/exact revision preconditions, and configuration generation fences. | APIs retain their status codes while malformed or ambiguous preconditions fail consistently. |
| Store interfaces | Give API/auth consumers narrower capability interfaces. | Assemblers retain the aggregate store, while consumers state which persistence operations they require. |
| Execution/accounting | Extract shared attempt lifecycle handling and transport-independent accounting orchestration. | Admission, dispatch claims, durable terminal acknowledgement, settlement and uncertainty recovery no longer depend on HTTP handlers. |
| Provider streams | Share one bounded raw-byte-preserving SSE frame reader across advisory, controlled and media paths. | Provider-specific reducers still own native finality and usage evidence. |
| Harness configuration | Share a structured Codex provider fragment and a trusted writer-target registry. | Printed and written provider/authentication settings agree, while ownership, stale-preview checks, backups and undo stay intact. |
| Availability | Add authenticated capability discovery and concurrent independent probes. | The Console distinguishes live readiness, explicit development simulation, disabled modules and unavailable backends before offering actions. |
| Vocabulary | Define module/plane and principal/actor namespaces, qualify overloaded resource names, and expose explicit mutation verbs. | Help, docs and the affected Console flows agree about what an operation does. |

The OpenAPI boundary is deliberately bounded. It does not claim to describe every
existing API route or generate every SDK convenience method. The conformance test
resolves actual Chi route patterns and compares each declared operation against
the mounted route and its explicit authorization policy. This guards against a
schema that merely agrees with itself.

The generation and client compatibility rules are documented in
[control-plane contracts](control-plane-contract.md); accounting boundaries are
documented in [execution coverage](quotaplex-execution-coverage.md).

## Data-preserving client behavior

Python and TypeScript access-point serializers expose the server's current
fields, preserve unknown extensions through edits, and keep explicit nulls,
empty lists and false values meaningful. Canonical typed edits take precedence
over their retained source values. TypeScript uses `lossless-json` so extension
integers beyond JavaScript's safe-integer range survive GET/edit/PUT unchanged;
typed numeric fields refuse unsafe values instead of rounding them.

The Go SDK preserves its public nested type aliases. When it reads a newer
access-point definition containing nested fields those aliases cannot represent,
it retains defensive provenance and refuses an unsafe typed replacement.
`UnknownNestedFields()` explains what the current SDK cannot retain. Upgrading
the SDK or using the complete raw `GetResource`/`PutResource` specification is the
explicit escape hatch. It never guesses how an extension from one array element
should be attached after the caller reorders or replaces that array.

Go's public `Budget` alias also stays compatible. Typed `BudgetRecord` reads
refuse unsupported or ambiguous specification fields before returning a reduced
object; the raw resource API remains available. This protects SDK reads and
subsequent edits. Arbitrary caller-side `json.Unmarshal` into the naked domain
alias retains ordinary Go unknown-field behavior.

The Console access-point form keeps each row's own source fields, including tool
policy and model routing/cache configuration. Unsupported routed-backend controls
are read-only while safe surrounding edits remain available. Multi-window budget
specifications are protected from the legacy single-window editor, with guidance
to use the CLI/API and the current revision. This is an intentional capability
boundary for the visual overhaul to extend.

Shared HTTP mechanics do not own browser authentication. The Console still owns
the session token and invalidation event; neither generated types nor module
metadata contain executable client code. Redirects do not forward credentials,
resource path segments are validated, cancellation covers response consumption,
and API refusals retain their machine-readable code and correlation identifiers.

## Execution and accounting remain evidence-driven

`execution.ResultEvidence` separates dispatch, protocol completion and usage
finality. Existing result booleans and receipt names remain compatible. A client
disconnect can coexist with final provider usage; a completed protocol can lack
final usage. Contradictory claims fail before they can release a reservation.

`execution.Run` owns a transport's claim/finish/cleanup sequencing. Cleanup has a
bounded detached lifetime so caller cancellation does not prevent durable
accounting, and failed terminal acknowledgement cannot be replaced by a weaker
deferred cleanup result.

`pkg/accounting` owns admission composition, dispatch claim recovery, native
resource pinning, cumulative observations, exact meter mapping, terminal outbox
acknowledgement, settlement and unresolved exposure. API adapters still establish
verified identity, membership, permissions and provider-specific evidence policy.
QuotaPlex still owns its exact multi-record transactions. Provider billing rules,
trust derivation and authorization are retained as domain logic.

Regressions include lost dispatch acknowledgements, terminal outbox retry/replay,
conflicting evidence, observed work misreported as unsent/cached/rejected, batch
acceptance retaining exposure, and cleanup after cancellation. The shared SSE
reader additionally fixes a real boundary defect: a line split immediately
before its newline could previously be mistaken for an empty event separator.

## Operational availability and protocol limits

`GET /api/v1/modules/capabilities` returns enabled/configured/ready/simulated
facts and a derived state with a fixed safe reason. It is authenticated and
tenant-scoped. Readiness metadata never grants operation permission.

Independent module, Kubernetes and Tape probes run concurrently within the
request deadline. Required module-dependency failures propagate to consumers;
an unavailable independent peer does not disable a healthy module. Optional
Kubernetes or Tape availability does not determine API process liveness.

The Console disables deployment or run mutations when their capability is
unavailable or cannot be verified, including when availability changes while a
confirmation is open. Development simulations remain available with a visible
notice. Public-client-only manifests remain usable without Kubernetes.

The MCP SDK replacement preserves AIPlex's supported protocol revisions and
read-only tool contract. Local adversarial tests uncovered two SDK integration
details that required narrow host adapters:

- Request cancellation is linked to the serving process lifetime as well as
  peer cancellation, so shutdown cancels active upstream API calls.
- A byte-only newline limiter enforces the 1 MiB inbound-frame limit before SDK
  decoding. This closes a decoder-read-ahead gap for a small frame followed by an
  oversized pipelined frame. JSON and protocol handling stay in the SDK.

Malformed input terminates the session; exact integer results survive scrubbing.
Qualification covers the pinned official SDK client/server pair, process stdio,
HTTP/gRPC fixtures, closable input and responsive output. It does not establish
interoperability with every installed harness version or cancellation of an
arbitrary blocking output writer.

## Vocabulary and command contracts

[The glossary](naming.md) defines the canonical terms. The changes preserve
existing wire fields and command spellings where a rename would break callers.

- A module has a lifecycle and descriptor. A plane classifies model, tool,
  agent or skill workloads; ClientPlex and QuotaPlex are not workload planes.
- A principal is a verified subject. An actor is the delegated caller. OAuth
  client IDs, ClientPlex registration IDs and profile IDs are separate namespaces.
- Model surfaces, access-point surface settings and client form factors are
  qualified. Deployment templates and deployed agents/servers are named explicitly.
- Client configuration plans, harness file-change plans, resource plans,
  deployment/network plans and quota plans have distinct effect boundaries.
- `resources create` asserts absence; `resources replace --expected-revision N`
  replaces a complete spec at an explicit positive revision; `resources apply`
  reads the current revision when omitted and performs one compare-and-swap.
- `a2a delegations record` records reported history. The existing `a2a delegate`
  spelling remains compatible; actual dispatch uses `invoke`.
- Status presentation keeps phase and outcome separate. Tape `terminal` and
  accounting `settled` do not imply successful execution.

The CLI's completion and help gates cover the new commands, and its generated
reference pages have been regenerated from the real binary.

## Measured query result

On the documented SQLite fixture of 10,000 rows with 20 matches, five measured
iterations produced:

| Mechanism | Time per query | JSON records decoded | Allocated bytes |
| --- | ---: | ---: | ---: |
| Previous decode-and-filter path | 64.42 ms | 10,000 | 26,720,680 |
| Indexed projection path | 0.423 ms | 20 | 153,419 |

That is approximately 152 times lower latency and 500 times fewer JSON decodes
on this fixture. It is one local measurement, not an end-to-end speedup,
throughput guarantee or production latency distribution. The complete workload,
reproduction command and database qualifications are in
[persistence contracts](persistence-contracts.md#recorded-local-benchmark).

## Upgrade and review notes

SQL startup applies a transactional projection backfill. Existing installations
need startup time and disk headroom proportional to the ledger. The earlier
version-1 stamp and all durable records remain intact. Triggers maintain the
new projections even when an older binary uses the previous insert shape during
a rolling upgrade. No automatic destructive down migration is added.

The first hosted CI run exposed a SQLite startup race before migration locking:
concurrent processes could open the database while another process changed its
journal mode. The follow-up acquires the canonical file lock before the first
driver connection. Deterministic regressions hold that lock and verify that a
waiting opener neither creates the database nor runs a connection-string PRAGMA.
Lock identity follows the pinned driver's path and URI semantics, including
symlink resolution before parent traversal; ambiguous forms are refused.

Firestore paged reads require the new module-resource composite index before
clients opt into paging. Lists without paging keys retain their existing array
response. Page cursors remain tenant/kind scoped, and an empty page can carry a
continuation. Caller-filtered access-point pages do not disclose denied names or
scan cardinality.

The Console's local SDK dependency is built by its install lifecycle, so a fresh
checkout supports `npm ci` followed directly by `npx tsc --noEmit`, development,
tests and production/release builds. SDK runtime dependencies are pinned;
generation tools are development dependencies. Application startup never
downloads a migration or protocol tool.

CI runs for stacked pull-request bases and adds generated-contract drift checks,
SDK suites, PostgreSQL 17 qualification, pinned sqlc regeneration and Firestore
paging coverage. Existing Go race, Console, docs, release, Rust and infrastructure
gates remain in place.

## Validation

| Gate | Observed result |
| --- | --- |
| Go build and vet | Passed across the repository. |
| Broad Go race suite | 4,460 passing test/subtest events across 75 tested packages; zero failures. Subsequent SDK/generator and SQLite startup changes passed targeted race and generation checks. |
| SQLite startup follow-up | Deterministic pre-connection locking and driver-identity regressions passed under the race detector; ten repetitions of the four-process concurrent migration test passed. The SQL-store tests also cross-compiled for Windows amd64 without CGO. |
| Real PostgreSQL 17.12 | Concurrent migrations, projection/filter/CAS/configuration contracts, legacy upgrades and migration-lock cancellation passed under the race detector. |
| Hosted Firestore emulator | 23 test/subtest events passed with zero skips, including paging, quota concurrency/recovery, usage and backfill. |
| Windows amd64, CGO disabled | API and CLI compiled. Runtime behavior on Windows was not exercised. |
| Real-binary end-to-end scenarios | All 76 scenarios passed across the full race-enabled run and the focused MCP rerun after correcting its optional-boolean assertion. |
| Local first run | `make demo` passed. |
| Runnable examples | 14 checks passed, zero skipped, with the declared SDK dependencies required. |
| Python SDK | 129 unit/contract tests passed; the opt-in local integration passed separately. |
| TypeScript SDK | 121 unit/contract tests passed; the opt-in local integration passed separately. Build and contract generation checks passed. |
| Real API SDK writes | Python and TypeScript each created, edited, compared and deleted a cloned access point; capability and paged-read checks also passed. |
| Console | 632 tests passed across 52 files; production build passed. A fresh SDK-dist-free installation also passed direct TypeScript checking. |
| Generated contracts | Go/OpenAPI, TypeScript/Python client artifacts and sqlc dialect outputs passed drift checks. |
| Existing schema and qualification helpers | Three public schemas and invalid fixtures validated; three qualification-helper tests passed. |
| Documentation | Production build and typecheck passed; 169 pages and 16,170 internal references checked. |

The broad Go run skipped three PostgreSQL cases that were covered by the separate
real PostgreSQL run. The remaining 21 skipped test/subtest events require the
Firestore emulator. The hosted CI lane subsequently passed its emulator checks;
local wire-level Firestore SDK tests passed, but no local emulator run is claimed.

The examples' first attempt failed because the execution environment injected a
SOCKS proxy without its optional Python dependency. The local-only rerun removed
that inherited catch-all proxy and passed. No repository behavior was changed to
hide the environment failure.

Local validation uses mock providers and disposable databases. No live provider
calls, production deployments, managed-cloud failover, invoice reconciliation,
live Kubernetes/Tape qualification or visual-browser qualification are claimed.
Rust authorization and infrastructure deployment were not changed or locally
requalified; their existing CI jobs remain enabled.
