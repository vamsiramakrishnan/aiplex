# Claude handoff: consumer behavior and system consistency

Copy the prompt below into a new Claude session. It is self-contained; that session
does not need the conversation that produced it. The baseline was checked on
4 December 2026. This is a work assignment, not evidence that the proposed fixes
or the parallel backend changes have shipped.

## Prompt

Work on `https://github.com/vamsiramakrishnan/aiplex` as the complementary
**CLI, SDK and Console consumer-consistency owner**. Review the current behavior,
then implement concrete, independently reviewable fixes with tests and docs.
Do not stop at an audit or a list of suggestions.

### Context and baseline

The published parent baseline is PR **#32**, branch
`improve/enforced-inspection-2026-12-04`, at commit
`6bd28bc281a33861f70b58badaaee0169aff4c21`.

The backend follow-up branch is `improve/tenant-authority-2026-12-04`, stacked on
that baseline. If its PR is published, use its current published head for your
consumer branch and record the full SHA. It supplies the tenant lifecycle and
authorization error contracts in `docs/tenant-authority.md`. If you started
before it was published, keep your changes isolated and coordinate the rebase;
do not copy an uncommitted backend worktree.

Verify the current PR state/head and local Git history before working. If the PR
has advanced or merged, report that fact and establish the published baseline with
the coordinating owner; do not silently omit newer fixes. Use a separate worktree
and branch, for example `improve/consumer-cohesion`. Do not change another
session's branch, reset its changes, or base your work on its uncommitted tree.
Record your actual base commit in every handoff and PR.

Two parallel workstreams exist:

- The backend team owns tenant suspension and consistent verified
  tenant/principal/actor/group authority across authorization and execution. It
  owns runtime authentication, tenancy, access-point admission, quota enforcement,
  provider dispatch, persistence and deployment controls.
- A UX overhaul is underway separately. Preserve its layout, navigation, styling,
  component structure and design choices. Your UI work concerns behavior, truthful
  state, copy and accessibility needed for those behaviors; it is not a redesign.

Read `AGENTS.md`, `CLAUDE.md`, `CONTRIBUTING.md`, `docs/naming.md`,
`docs/control-plane-contract.md`, `docs/request-lifecycle.md`,
`docs/enterprise-enforcement.md`, `docs/tenant-authority.md` and `docs/modules.md`. Code and tests establish
current behavior; a proposed design in a guide is not an implemented API.

### Ownership and coordination

Before editing, send a short initial report containing the base SHA, the highest
value reproduced gaps, exact files you claim, tests you will add, and any shared
contract questions. An ownership claim is coordination, not a reason to pause all
work. Continue with safe independent fixes after that report. If another owner
already has a file, propose the smallest change and work elsewhere until the
overlap is resolved.

Your candidate implementation areas are `cmd/aiplex-cli/`, `sdk/aiplex/`,
`sdk/python/`, `sdk/typescript/`, and consumer adapters, hooks, behavior helpers
and tests in `console/src/`. Claim individual files, not blanket ownership of
these directories. Prefer shared adapters/hooks/formatters over page rewrites.
Coordinate any required page/component edit with the UX owner.

The backend team owns `cmd/aiplex-api/`, `internal/`, runtime/domain packages under
`pkg/`, `authz/`, `policies/` and `deploy/`. Treat `schemas/`,
`tools/controlplanecontract/`, generated artifacts, canonical DTO fields, wire
enums, operation IDs, error-code meanings and shared naming definitions as
**coordinated contracts**. Propose changes to their owner with a minimal example
and compatibility impact before changing them. Do not create competing DTOs,
error taxonomies, status enums, tenant selectors or authorization interpretations.
Coordinate CI, dependency and lockfile changes as well.

Consumer handling of the new tenant-authority behavior must use the backend
owner's actual published error/response contract and fixtures. Do not invent the
future codes or make the UI enforce a guessed tenant policy. If no collaboration
channel is available, put the proposal and exact requested contract in your
handoff for the user to relay, and continue the independent work.

### First deliverable: behavior and vocabulary matrix

Trace complete user journeys, starting with sign-in/whoami, tenant denial,
access-point discovery, client configuration, model/tool/agent invocation,
budget edits, usage inspection and operational availability. Build a concise
matrix with these columns:

`journey | canonical noun/verb | CLI | Go/Python/TS SDK | Console | API operation |
identity/tenant scope | revisions | evidence/unknown semantics | errors/recovery |
source/test | gap/owner`

Follow the noun and verb meanings in `docs/naming.md`. Distinguish OAuth agent
registration, shared-agent definition, deployed instance and agent connection;
principal and actor; model surface and access point; create, complete replacement,
apply, patch, invoke and reported history. Preserve compatibility aliases; do not
rename public APIs wholesale to make the matrix look uniform. Record unsupported
coverage explicitly rather than adding a pretend success path.

### Evidence must justify every claim

Treat the following as separate facts, not a new universal wire state machine:

| Claim | Required evidence and limit |
| --- | --- |
| Configured | A saved or rendered configuration exists. State whether it was only planned or actually written. |
| Authenticated | The server verified the credential for the relevant identity/audience. A locally stored token is insufficient. |
| Authorized | Current server policy allows the specific caller, tenant, target and operation. A role badge or readiness response is insufficient. |
| Admitted | Tenant lifecycle and current authority allow this attempt, together with applicable access-point and quota checks. Say which checks apply; admission is not dispatch. |
| Dispatched | The execution evidence establishes dispatch to the target. A click, HTTP acceptance or resource registration is insufficient. |
| Measured | The relevant usage observation exists, with its source, coverage and finality. Separate observed, reported, estimated, partial and unknown values. |

Reuse existing domain state, phase/outcome, capability and execution evidence.
`configured`, `ready`, `simulated`, `settled` and `terminal` are not interchangeable
with successful authorized work. MCP connectivity, enrollment, a published agent
card, a federation binding or a generated plan never proves model routing,
inspection, agent spawning or usage accounting.

### Implement concrete consumer fixes

1. **Errors and recovery.** Preserve stable server codes, safe explanations,
   request/trace identifiers and retry metadata across CLI, SDKs and Console.
   Distinguish sign-in failure, permission denial, revision conflict, throttling,
   unavailable authority/backend and malformed response. Display permission or
   authority failures as errors, never as an empty successful inventory. Do not
   clear valid sessions merely because an authorized operation returned a denial.
   Never repeat a possibly committed mutation automatically after an uncertain
   result; retain operation identity and offer the documented reconciliation path.
2. **Loading and status.** Separate initial loading, verified empty results,
   refresh failure, stale data, disabled capability, simulation and unknown state.
   Scope caches and selections to the actual authenticated principal/actor/tenant
   contract. Cancel obsolete requests and streams; late responses must not restore
   data or action availability from a previous identity/context. Client controls
   explain server authority; they do not replace it.
3. **Exactness and unknowns.** Preserve missing/null versus known empty, explicit
   false and zero, large integers, money/currency/scale, and unknown group evidence.
   Never turn absent counts, prices, costs, trust ratios or usage into zero or
   success. Do not total partial pages as complete results. Continue empty pages
   with cursors, honor cancellation, and surface truncation/work bounds.
4. **Safe mutations.** Full-spec PUT is replacement, not merge. Preserve fields
   the editor/SDK does not modify or refuse an unsafe edit with usable guidance.
   Keep nested extensions with their objects, canonical-field precedence, exact
   revisions and CAS conflict handling. Do not fetch a newer revision silently to
   overwrite a concurrent edit. Preserve existing Go public aliases and documented
   raw-resource escape hatches.
5. **Compatibility and guidance.** Check help, error hints, empty states and
   deprecation messages against commands/routes that actually exist. Keep old
   spellings usable where promised; document the successor and exact behavioral
   difference. Claim local mocks, generated artifacts and live qualification
   separately. Consumer guidance must not promise recursive delegation or
   provider-internal interception that the runtime does not implement.

Extend the existing shared mechanisms: `@aiplex/sdk/transport`,
`@aiplex/sdk/sse`, generated wire types, `console/src/api/`,
`console/src/hooks/useCapability.ts`, `console/src/components/StatusBadge.tsx`,
and the existing CLI error/mutation helpers. Verify the current implementations
before deciding that a mechanism is missing. Do not build a parallel quota,
identity, transport or readiness framework.

Do not bypass an access point to make an operation appear to work. Do not invent
credential brokers, native BAIC endpoint overrides, secret propagation, unsigned
tenant/group headers or alternate routes around denial. Keep secrets in the
repository's supported references and credentials out of diagnostics. No live
paid provider calls, cloud mutations or production data are needed for this lane.

### Tests and integration

Add behavior regressions that reproduce each defect before the fix and exercise
the actual adapter, command or rendered interaction. Prefer assertions such as
“denial remains visible”, “no request was sent”, “stale identity data cannot
reappear”, “unknown remains unknown” and “unmodified policy survives edit/save”.
Do not substitute snapshots of your implementation or weaken existing assertions.
Use local/mock services with explicit limits; tests may not assume a live backend.

Run targeted tests first, then the affected package gates. Relevant existing
commands are:

```bash
go test -race ./cmd/aiplex-cli ./sdk/aiplex -count=1
go run ./tools/controlplanecontract --check
npm --prefix sdk/typescript run check:contract
npm --prefix sdk/typescript run typecheck
npm --prefix sdk/typescript run build
npm --prefix sdk/typescript test
python -m pytest sdk/python/tests
npm --prefix console test
npm --prefix console run build
```

Use the existing toolchains and declared dependencies; follow repository setup
instructions and installation permissions. `npm --prefix console ci` also
installs/builds the local SDK through lifecycle hooks: do not run competing SDK
installs against that same worktree. Preserve fresh-checkout behavior. Generated
contract checks are read-only unless the contract owner has agreed to a change;
regenerate through the documented generators, never by editing generated output.

Report exact commands, tested commit, pass/fail/skip counts and environmental
limitations. A resource-killed suite is not a pass. If deterministic sharding is
needed, retain the complete test inventory and results for every shard. Do not
turn fixture success into a production/enterprise/provider compatibility claim.

### Deliverables and handoff

Deliver small reviewable PRs, each with a concrete problem, code fix, meaningful
regression tests, user-facing documentation/changelog entry, and compatibility or
migration notes. State “none” with a reason when no migration is required. Keep
independent fixes separate from work waiting for a backend contract; do not merge
or deploy the PRs yourself. Preserve unrelated user changes and the UX overhaul.

Use this handoff format after the initial review and for every completed slice:

```text
BASE / HEAD: exact commits; PR/base branch
OWNER / FILES: claimed files, overlaps and coordinating owners
OBSERVED PROBLEM: reproducible behavior, source anchors, before-fix evidence
CHANGE: resulting user behavior and why it is correct
CONTRACT: existing contract used; any agreed change, owner and compatibility impact
EVIDENCE: configured/authenticated/authorized/admitted/dispatched/measured claims
VALIDATION: exact commands, tested SHA, counts, skips and remaining limits
COMPATIBILITY / MIGRATION: aliases, revisions, persisted data and rollout impact
BLOCKERS / REQUESTS: smallest concrete question or artifact needed from another owner
DELIVERY: commits/PR links, changelog/docs, next independent slice
```

Start with the review and file claims, then complete the independent implementation
work. Keep every unknown explicit and every success claim tied to evidence.
