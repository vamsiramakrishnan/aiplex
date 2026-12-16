# AIPlex behavior contracts

An operator approves a credit. The store commits it, the connection drops,
and a second replica receives the retry after the operator revoked the credit.
The final allowance must exclude that grant. The operator can determine why.
A unique request ID on the original HTTP call alone cannot deliver that result.

Use these contracts when changing the portal, gateway, clients or stores.
Each defines a decision, the evidence that survives a failure and the next
action available to the caller. Run `make behavior` with a populated Go
module cache. The [evidence list](https://github.com/vamsiramakrishnan/aiplex/blob/main/tools/qualification/behavior.py)
binds each heading to required tests. A missing test, duplicate pass, skipped
subtest or failed check fails qualification. CI also runs `make mutate` to
verify that selected regressions trigger the intended assertions.

## Design a change

1. Write a concrete history before choosing a handler or schema. Identify the
   actor, tenant, protected resource, competing actor and last durable fact.
2. Put the decision at the narrowest shared boundary that owns that fact.
   Specify which concurrent operation wins and how a retry observes it.
3. Exercise the success path, then drop an acknowledgement, change replicas,
   cross an expiry or reverse completion order. Assert both what the caller
   learns and what happened in the store or provider journal.
4. Add the failing history to the evidence list. For interface changes, share
   a wire fixture across SDKs and exercise the restricted role in the Console.
   Include old records, activation order and rollback in the design.

## Delegated sessions

### `session.refresh` Preserve a valid login during an outage

Concurrent callers on one broker share the result of one in-flight refresh
for one session. A cancelled waiter returns promptly. The broker can finish
saving a rotated token after the last waiter leaves. A login or revocation
that commits while refresh is pending takes precedence over the late reply.

An explicit, unambiguous `invalid_grant` on HTTP 400 or 401 requires sign-in.
A session-policy challenge explains the reason. An outage, bad client
configuration or ambiguous reply preserves the grant. Return a recoverable
service error and let a subsequent independent request try again. Coordination
within one broker cannot serialize two independent Secret Manager writers.

### `session.storage` Retire only a superseded version

Check requested replica and key placement before sending a session payload.
Verify the version returned by the store. On append, retire only the
immediate predecessor of the committed version in that session. Never guess
a target from a read of `latest`. A repeated sign-out can finish cleanup
behind an existing tombstone.

### `session.recovery` Recover after a commit loses its cleanup

An append commits and the broker crashes. Ordinary access can still read
the current grant. Before refreshing through Secret Manager, confirm or
finish retirement of the previous version. If that fails, preserve the
grant and return a retryable service error before the provider exchange.
Sign-out remains possible. A pending destruction counts towards storage.

An independent operator can inventory older versions without reading payloads.
An audit changes nothing. An explicit bounded pass protects the current
version, including a sign-out marker. Require unambiguous metadata, a
confirmed newer version and an unchanged candidate ETag. Never spend a
second write on the same uncertain response in one pass. Rerun from the
provider history after a restart. Report partial failures.

### `tools.lifetime` Expire disposable authorization secrets

The caller might never complete sign-in. Give each new Secret Manager
verifier and token generation an absolute expiration at creation. A refresh
cannot extend the grant. Clean up terminal verifiers and preserve a grant
whose write may have succeeded. Separate shared client registrations from
these time-limited records.

## Operator workflows

### `budget.authority` A scoped operator can complete the permitted task

An operator with the pinned identity and exact tenant and budget grants can
open that budget and manage its adjustments without listing every budget.
The server checks each target independently. Unrelated tenants, wildcard
grants, delegated requests, override groups and definition changes stay out
of scope. A failed or incomplete read leaves the editor unable to save.

### `budget.grant` Credit an approval at most once

A supplied grant ID belongs to one tenant, target and normalized scope. Write
the grant and its permanent claim atomically. A lost reply followed by a retry
of the same single grant preserves the amount, original expiry, attribution
and revision. Changed terms conflict. A different writer cannot reuse a
revoked grant to add credit. Only a new approval gets a new ID.

Omitting the ID on a single POST requests a new credit each time. An explicit
blank or null ID is invalid. At capacity a single POST can reclaim an expired
entry only if its durable claim survives. Pre-upgrade grants without claims
have no such protection after removal. See [retry semantics](budgets.md).

### `budget.edit` Limit an edit to what the operator reviewed

An inline override changes one selector. Preserve sibling windows, pinned
periods and existing grants. Use the revision that was displayed. On conflict,
reload and review before trying again. Bind deletion to the same reviewed
revision. A full replacement may explicitly remove entries. It cannot rewrite
the terms or attribution of a live keyed grant.

### `budget.batch` Distinguish a receipt from an interrupted operation

A named budget pins the batch key and canonical payload before the first
write. Reusing a key with different terms conflicts, even for disjoint
principals. The same key returns the completed summary or an explicit pending
state. A receipt can contain row failures. A large replay may omit row details.

Each grant and its claim share a transaction. A transaction error with unknown
outcome leaves the operation pending. Reconcile affected scopes before
submitting outstanding changes. A dry run makes no writes. Override-group
batches use per-scope IDs and bounded transactions, without a batch receipt
that can prove completion after a lost reply.

## Developer and provider workflows

### `voice.native` Disclose native voice restrictions before rollout

A developer needs spoken interaction with an existing Antigravity conversation.
A gateway plan must disclose the loss of native dictation and voice even when
the gateway itself uses delegated OAuth. The same warning must reach the
client plan, enrollment bundle and connection instructions.

[Inspect Hub settings](voice.md) before login without relying on a working
AIPlex context. A gateway conflict is actionable. A missing conflict, an
enterprise pin, a successful text call or a separate Gemini Live session
cannot establish native speech support. Keep settings values private.
Qualify text, dictation and live conversation independently.

### `voice.session` Keep a spoken prompt under the caller's control

A developer opens a [voice page](voice.md) and starts dictation. Only the
selected access point can admit the session. A second tab cannot open another
stream while the first is active. A refusal ends the attempt without a direct
provider retry. Audio starts flowing only after the provider accepts setup.
Cancelling while the gateway handshake is pending must stop the upgrade
before setup can request admission. Disconnecting closes the upstream
session without replaying recorded speech.

The last caption can arrive after the last turn. Finish drains late captions
within a deadline. A resumed microphone or a second utterance during
continuous dictation cannot reuse the previous turn's completion. Separate
the speaker's transcript from model audio, replies and tool requests. Only
explicit review and return of a finished prompt can write it to stdout,
once. Never put audio or transcripts in a usage record.

Record the same usage for text and binary Gemini Live JSON messages. Later
activity without a fresh snapshot leaves a lower bound. In the enterprise
journey, two sessions consume a two-request budget. The third must stop
before the gateway opens a provider connection.

### `budget.refusal` Tell the developer what prevented admission

The deciding transaction supplies remaining balance, required reservation and
the limiting window. A caller can have money left and still lack enough for
the next request. Show direct members the shortfall. Preserve parent privacy.
When a delay is available, recheck the balance then. Never invent a reset or
automatically retry a final refusal. Preserve the local reason across native
protocols and SDKs. A provider's own 429 retains its meaning. A successful
fallback carries no failed-route refusal metadata.

### `spend.reserve` Bound every feasible usage split

Check all applicable budgets together. Only combine mutually exclusive token
classes with a verified shared ceiling. For each currency use the largest
applicable rate in each group and round the total conservatively. Keep the
individual meter limits. Charge actual usage at the original individual rates.
Absent proof, retain independent ceilings. This is a local tariff guarantee.
Provider pricing and ceilings require independent qualification.

### `spend.settle` Account for one outcome once

A request aborted before dispatch releases its hold. A dispatched request
without conclusive usage retains its exposure across restart. Terminal
evidence binds the claim, model, pricing decision and counts. Identical
evidence replays cleanly. Conflicting evidence cannot replace it. A cache hit
or rejection keeps its terminal pricing decision when a receipt is completed.
Compare every transition against independent balances for gross spend, net
spend, tokens and requests using `FuzzQuotaSettlementHistory`.

### `spend.overrun` A discredited limit cannot authorize another dispatch

Record actual usage when known. Recheck exposure before dispatch, including
holds admitted on another replica. A covered violation may switch to
independently attested full provider limits. Disable shared-bound pricing in
that state. Model drift, missing fallback evidence or a breach of the full
limits blocks the binding. A late, weaker result or elapsed time cannot clear
that decision. Correct the evidence and activate a new policy revision.

### `spend.renew` Keep unrelated traffic serving through expiry and renewal

Evaluate expiry at admission and dispatch. A well-formed expired attestation
disables only its binding. Malformed configuration still fails startup.
Simulation uses the same resolved billing account, region, model and version
as dispatch. Alert on approaching expiry and material changes in outstanding
holds. Repeated identical warnings can be throttled without releasing holds.

Renewing one tenant fences its stale replicas. Preserve the other tenant's
policy generation and quarantine. For a legacy shared configuration, first
restart with the unchanged manifest as described in
[QuotaPlex integration](quotaplex-integration.md).

## Getting a team online

### `onboarding.context` Use one deployment for the entire command

Resolve the selected context and validate its URL before discovery or refresh.
A missing selected profile is actionable configuration damage. Stop before
contacting a server. A fresh machine can still use the local default.
If a second shell changes contexts during the health check, finish diagnosis
against the original API. Bind the generated helper and the access point to
that same selection. A later command may observe the change.

### `onboarding.files` Leave a recoverable client installation

Show the exact files and manual steps. Keep tokens out of generated settings.
For Antigravity, writing MCP settings establishes only the tools connection.
Before applying a multi-file change, check every reviewed file, including the
unchanged ones. Preserve user settings and retain a backup for undo.

Restores verify the original bytes against their recorded checksum. If the
process stops between files, retry against the partially restored state.
A conflicting edit stops the reviewed plan. Publish the completion marker only
after verifying the restored files. A failure to publish leaves the operation
retryable. Each rename is atomic. The filesystem provides no transaction over
the entire set.

### `onboarding.team` Restart without replacing a team's choices

Reject conflicting tenant assignments before applying the organisation plan.
Generate scoped deployment grants. Keep the development server local. Reseeding
a persistent stack preserves edits and reports an incompatible existing surface
so the operator can reconcile it before retrying.

## Identity, policy and collaboration

### `tenant.lifecycle` Enforce the latest tenant decision

A stale replica cannot undo a suspension with an old revision. Re-read the
lifecycle record for reactivation. Take the tenant from verified identity.
A foreign resource ID looks absent and cannot be used to enumerate another
tenant's access points, runs or receipts.

### `identity.federation` Preserve the actor across a handoff

Match the issuer, audience, workforce or workload pool and subject to one
configured identity. Resolve an agent to its bound principal. Reject ambiguous
provider matches and preserve the originating user's tenant when acquiring
a delegated connection. Changing the calling tool cannot widen the grant.

### `identity.membership` Do not turn incomplete evidence into membership

Use complete, bounded directory expansion. On provider failure, cycle or
incomplete pagination, stop any decision that requires the missing group
evidence. A revocation invalidates an in-flight cache fill. The next decision
requires a fresh observation from the configured authority.

### `policy.decision` Apply an approval only to the reviewed operation

Evaluate a tenant's immutable policy snapshot against source-qualified
groups. Enforced restrictions narrow permissions. Audit mode preserves the
decision it observes. Reject self-approval and expired grants. Bind elevation
to the reviewed action and arguments, including across delegated steps.
A failed expiry write cannot extend the grant.

### `policy.content` Preserve inspection across protocol boundaries

Run the request hook chain once per routed request. A mask cannot hide a
denial. Streaming inspection must see content split over frames and remove
all copies of a redacted value in the supported format. A dry run leaves
no policy result in the ledger.

### `agent.delegation` Keep delegated work attributable to the root

Reject cyclic chains. Bind each child to its admitted parent and charge
shared limits at the same decision. Preserve partial child outcomes when a
later step fails. Check authority again before provider dispatch. Deliver
A2A events incrementally and enforce task termination.

### `tools.discovery` Advertise only the tools actually discovered

Merge duplicate catalogue entries, follow bounded pages and check that a
registry response names the requested server. Keep credentials as references.
A disabled source makes no remote request. Closing an MCP session cancels
outstanding work. Reject oversized frames even after a valid one.

### `tools.dispatch` Keep approval valid until the tool call leaves

Only one replica claims an OAuth callback. A rotated grant supersedes a late
refresh. Recheck admission before credential acquisition and dispatch. Apply
argument rules to the bytes that will be forwarded. A denied list or call
retains its typed failure and sends no tool request.

### `catalog.publish` Make the reviewed version the one consumers get

Concurrent publishers cannot replace an immutable skill version. Validate
agent dependency graphs before sharing. Evaluate tenant, visibility, version
pins, delegation and trust on each use. Reported analytics cannot establish
managed trust. Re-evaluate it after a digest change or quarantine.

### `workspace.evidence` Distinguish stored facts from unverified reports

Enforce namespace visibility, revision, capacity and expiry on shared memory.
A conflicting write cannot silently replace a newer value. An unsigned
workspace report stays unverified. Preserve unknown run effects for follow-up
and keep other tenants' evidence private.

## Delivering a model response

### `routing.retry` Make every additional provider attempt deliberate

Recheck admission after acquiring credentials and before serving a cache hit.
An eligible cache hit makes zero provider attempts. Skip ineligible backends. Default retries require evidence that work did not
execute. Honour the configured delay cap. A bounded replacement for an
oversized provider error preserves retry timing in seconds or milliseconds.
The first committed response byte permanently closes the fallback window.

### `routing.health` Protect the next request after a failure

One caller probes a recovering backend. Cancelling the probe must free the
slot without counting another provider failure. An interrupted upstream read
after headers counts against provider health even when replay is impossible.
A downstream disconnect carries no provider health verdict. Make that decision
even when usage recording is disabled.

### `stream.completion` Require the provider's actual completion sequence

Feed the same ordered events through any transport split. Keep usage and
protocol completion separate. A message needs its start, terminal delta
and stop in order. Bedrock metadata alone cannot close a generation. A
media completion belongs to its operation and must be counted once.
Malformed or contradictory data cannot upgrade earlier partial counts to
final usage. A controlled stream withholds the success tail on failure.
An advisory relay may already have delivered bytes.

### `stream.disconnect` Stop reading when delivery fails

While the caller blocks, bound upstream reads. A failed write or flush ends
delivery, even when the next upstream read would return EOF. Finish the
lease once. Release a provably undispatched reservation. Preserve unresolved
provider work after dispatch and let recovery use the original claim.

Include the last translated event in the delivery result. If the provider
finished but the client never received that event, keep the verified usage
and record a client disconnect. If the provider connection broke after a
stop marker, suppress the translated completion and retain only partial evidence.

### `edge.forward` Preserve the decision across the proxy

Use the configured single hop and caller identity. Keep all six supported
wire formats subject to the same admission and transformation decisions.
Missing usage remains unknown. A later observation may supply missing counts
but cannot contradict a committed count. Drain the processor on shutdown.

### `edge.enrollment` Bind a managed request to the enrolled device

Validate an assignment and its lifetime before issuing or using it. Bind
the proof to the exact request and configured origin. On signer failure
stop delivery. Preserve streaming to the approved destination. These local
fixtures cover a cooperating Linux client. They cannot establish that a
particular workstation or application uses the broker.

## Operations, recovery and upgrades

### `fleet.rollout` Preserve the current operator decision

Read a retry against the stored revision. A later edit or pause cannot be
reported as the original successful operation. Retiring a ring does not
erase a completed creation. A delayed delete cannot detach a replacement
rollout with the same name. Derive drift from device receipts and the active
rollout direction.

### `sandbox.release` Return capacity only after durable cleanup

Pin delegated reservations to the parent's generation. Failure to commit a
receipt retains capacity across restart, including the last slot and MiB.
Replaying the same committed receipt after a lost reply returns that decision
even on a replica whose clock trails the reservation. A lagging clock cannot
create a new decision before the reservation began.

### `quota.capacity` Keep shared limits consistent under contention

Apply every matching limit together. Preserve the shared counter across
model aliases and the configured civil window across daylight saving time.
Wait for every limiting rate bucket. A denial cannot spend scheduling credit.
A late abort cannot revive an expired loan. Return shared concurrency only
once when its last owner finishes.

### `recovery.settlement` Let only the current worker publish a result

A provider read can outlive its lease. Check the owner and generation in
the transaction that accepts the first immutable evidence. A superseded
worker leaves the hold untouched. Verify both attempt and evidence digest
before processing a recovery index entry. Inconsistent entries keep their
exposure visible and cannot consume a different attempt. After a crash
between enqueue and acknowledgement, resume from durable evidence without
dispatching or charging twice.

### `recovery.configuration` Resume reads and writes at the right revision

Two editors of one revision get at most one winning write. Revalidate
dependencies and use fresh state when the store retries a transaction.
Keep tombstones and page cursors scoped to their tenant. Stop on repeated
cursors or a cancelled traversal instead of duplicating rows.

### `recovery.modules` Keep independent capabilities available

An unavailable required dependency makes its consumers unready. Isolate slow
modules from healthy independent ones. A startup deadline cannot stop the
worker it started. If cleanup fails, keep the dependencies needed for retry.

### `deployment.apply` Show what actually happened to infrastructure

A preview has no applied state. Bind approval to the exact plan and journal
the action before execution. An ambiguous external result requires
reconciliation before another attempt. Preserve failure and cleanup inventory
on cancellation. Never report success when persistence or cleanup failed.

### `governance.apply` Keep external changes single-use

Bind a saved plan to its provider and revision. Reject provider drift before
writing. Concurrent applies can claim only one external action. Missing a
receipt after the action requires reconciliation. Exercise AWS, Entra and
Google adapters with local responses and no external side effects.

## Explaining outcomes

### `audit.export` Expose an incomplete export

Concurrent audit appends preserve chain continuity through restart and
legacy rows. Verify the chain and signed receipts against the expected key.
Consumers must check the export's terminal status before relying on its
contents. A partial download cannot establish completeness.

### `usage.reconcile` Preserve the difference between zero and unknown

Use exact rates for eligible meters. Omit conflicting catalogue prices.
Retain unknown counts and costs in summaries and exports. A backfill cannot
rewrite settled or reported cost. Preserve licensed users with zero activity
when the operator requests them. Reconcile gross and discounted costs separately.

### `observability.signals` Report operational facts without inventing usage

Record token counts only when known. Bound telemetry dimensions and alert
deduplication windows. Emit content-free governance events. Distinguish a
local refusal from an upstream error and keep the original error body.

## Cross-component checks

Use the same failure history on both sides of an interface. Local package
tests identify the owner of a decision. The following independent checks
exercise what a caller actually observes.

| Journey | Required outcome | Additional evidence |
| --- | --- | --- |
| An administrator loses a write response | Keep the grant ID, reload the committed tenant record and bind the next edit to the new revision. An incomplete body cannot appear as an empty list. | Console `budgetAdjustments.test.tsx` and `tenant_write_recovery.test.tsx` |
| A run stream drops during a session switch | Continue polling an active run, merge events by sequence and discard all late results from the previous session. | Console `run_stream.test.tsx` and the browser journey suite |
| A client reaches the budget boundary | Agree on refusal, retry and remaining balance across CLI, Go, Python and TypeScript. One admitted request reaches the provider. The refusal sends none. | Shared SDK error fixtures and `make cross-client` |
| An operator changes a scope | Match the shared scope vectors and account for every declared difference. Retire obsolete exceptions. Preserve a denial when reporting it fails. | Rust `scope_vectors.rs` and `denial.rs` |
| An operator upgrades a deployment | Preserve settings, tenant checks and settled spend across replacement. Handle competing writers at the backing store. Verify the previous chart can be restored before activating new fields. | Version skew suite, PostgreSQL transaction tests, Firestore emulator and Helm upgrade job |

## Scope of the evidence

Run `make behavior` on Linux with a populated Go module cache. The runner
checks every production Go package under `cmd`, `internal`, `pkg` and
`sdk/aiplex`. Generated SQL, shared sandbox types and the API entry point
are exercised through their consumers. A new package needs a decision and
a test. Coverage here means a named history at the boundary. It does not
prove every possible interleaving or every deployment.

Run `make certify BINARY="$PWD/bin/aiplex"` to exercise the release binary
with loopback issuers, providers, client files, mixed workloads and restarts.
Run `bash tools/qualification/version-skew.sh` with the v1.5.0 commit
available locally to check both upgrade orders and rollback on the original
database. Read [compatibility](compatibility.md) before activating new fields.

CI separately checks Console workflows, SDK wire fixtures, the Rust
authorization service, SQL adapters and deployment manifests. For actual
deployments, qualify identity, storage, provider limits and pricing using
the [production checklist](production-qualification.md).
