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

## Product requirements

A team can point different clients at one access point, keep provider keys
off workstations, enforce shared limits and explain what happened. Only
managed traffic carries these guarantees. Each row names a failure a caller
can observe and the decisions that prevent it.

| Requirement | Customer outcome | Failure to prevent | Primary contracts |
| --- | --- | --- | --- |
| `connect` | Use a team route with an existing client and undo the change. | An edited config or a working tool connection is mistaken for a governed model or voice session. | `onboarding.context`, `onboarding.files`, `onboarding.team`, `voice.native`, `fleet.rollout` |
| `identity` | Carry the verified tenant, person and actor through every handoff. | A suspended user, unverified group or different device inherits access. | `tenant.lifecycle`, `identity.federation`, `identity.membership`, `edge.enrollment`, `agent.delegation`, `agent.protocol`, `request.ownership` |
| `credentials` | Keep credentials on the server and retire them when their work ends. | An outage revives a revoked grant or each refresh leaves another billable copy. | `session.refresh`, `session.record`, `session.storage`, `session.recovery`, `tools.lifetime` |
| `authorize` | Use only approved tools, models, skills, memory and agents. | A new protocol, delegated call or changed artifact bypasses review. | `policy.decision`, `policy.content`, `batch.models`, `tools.discovery`, `tools.dispatch`, `tools.compose`, `catalog.publish`, `trust.quarantine`, `workspace.evidence`, `edge.forward` |
| `allocate` | Share capacity across workloads while preserving individual limits. | Concurrent admits overdraw a budget or a retried approval creates credit twice. | `budget.authority`, `budget.grant`, `budget.edit`, `budget.batch`, `budget.refusal`, `quota.capacity`, `rate.caller`, `task.verification`, `sandbox.release` |
| `deliver` | Finish a managed request or report its last known state. | Failover repeats a side effect, loses a stream or bills for a denied attempt. | `routing.retry`, `routing.health`, `upstream.failure`, `stream.completion`, `stream.disconnect`, `voice.session` |
| `settle` | Bound spend before dispatch and settle from durable evidence. | A timeout releases unproven exposure or an old worker charges a caller twice. | `spend.reserve`, `spend.settle`, `spend.estimate`, `spend.overrun`, `spend.renew`, `batch.settlement`, `recovery.settlement` |
| `explain` | Trace a decision, cost or missing measurement to its source. | An incomplete export, advisory signal or missing price looks authoritative. | `audit.record`, `audit.export`, `usage.reconcile`, `routing.simulate`, `alerts.delivery`, `observability.signals` |
| `operate` | Upgrade, restart and roll back without losing approved state. | A stale edit, repeated deployment or incomplete shutdown changes active work. | `capacity.lanes`, `capacity.fetch`, `recovery.configuration`, `recovery.copy`, `recovery.modules`, `deployment.apply`, `governance.apply` |

Run `python3 -B tools/qualification/behavior.py --trace` to inspect the
mapping from these requirements to named Go tests, release journeys,
fault injections and separate checks. This prints the plan only. A
contract has one primary requirement. Each requirement needs at least one
release journey and one targeted mutation. They can exercise different
decisions under the same requirement. Use the individual contract's
witnesses to see exactly which decisions the tests cover.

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
5. Generalize the decision. Keep organization names, project IDs, prices
   and exceptions in configuration. Exercise two tenants with different
   rules. For every durable write, name the owner, expiry or retention rule,
   recovery after a lost reply and the maximum work of a single retry.

## Delegated sessions

### `session.refresh` Preserve a valid login during an outage

Concurrent callers on one broker share the result of one in-flight refresh
for one session. A cancelled waiter returns promptly. The broker can finish
saving a rotated token after the last waiter leaves. A login or revocation
that commits while refresh is pending takes precedence over the late reply.

A provider that replaces the refresh token on every use can end the grant when
it sees a used one again. One replica at a time therefore holds the refresh
claim, and the others wait for its result. The claim of a replica that stopped
runs out. Two exchanges at once are fine for a provider that returns the same
refresh token. A refusal that one replica gets cannot end the session that
another one has stored.

An explicit, unambiguous `invalid_grant` on HTTP 400 or 401 requires sign-in.
A session-policy challenge explains the reason. An outage, bad client
configuration or ambiguous reply preserves the grant. Return a recoverable
service error. Then leave the provider alone for as long as it asks, up to a
minute, or for a few seconds: calls must not add to its load while it cannot
answer.

Refresh a token that calls use before it expires, so that they do not wait for
the provider. Leave one that no call used. A failed attempt keeps the current
token. Bind the result to the exact grant generation and profile. Bound the
tokens in memory and the refreshes at one time.

Persist a rotated grant or changed scopes before dispatch. When the store
refuses, the replica has the only valid refresh token. It keeps the grant, renews
its claim so that no replica sends the used token, and tries again until the
store takes it. The others refuse at once meanwhile: a call that waits holds a
request slot. Tell the operator how many sessions only this replica has. A
shutdown waits for a running exchange and tries once more to store what is left.

### `session.record` Give every replica the same answer about a session

One record names the version of the secret in use, or the reason why the
session ended. Read it before each use of a token and change it only at the
revision that was read. A sign-out, a new sign-in or a refused grant on one
replica then applies to the next call on every other one, and every refusal
names the same reason. When the record cannot be read, refuse the call and keep
the session. A call that already has its token goes on.

### `session.storage` Keep one grant, in the place the operator chose

Check requested replica and key placement before sending a session payload.
Verify the version returned by the store once, and keep the result for all
replicas and restarts. A session in another place needs a new sign-in, which
moves it without an administrator. Until then destroy nothing, so that a
setting changed by mistake can be changed back.

Destroy only versions that a committed one replaced. Never guess a target from
a read of `latest`. The version of a write that lost against another one leaves
no grant behind.

A sign-out stops every replica first. The grant stays until the provider has
revoked it, because nothing else can revoke it later. A refresh that is running
at that moment hands its new refresh token to the sign-out. Say which step is
missing, and let a repeated sign-out go on from there without another marker. A
sign-out that is still at work leaves a later sign-in alone, even before the
sign-in has recorded its version.

An unchanged grant can refresh its access token without a durable write. Stores
whose replicas do not share versions retain the durable refresh path.

### `session.recovery` Recover after a commit loses its cleanup

An append commits and the broker crashes, or the record cannot be written.
Ordinary access can still read the current grant. A rotated grant that no
record names is found again, because the provider no longer accepts the old
one. Before the next refresh finish the retirement of every replaced version.
If that fails, preserve the grant and return a retryable service error before
the provider exchange. Sign-out remains possible. A pending destruction counts
towards storage. A restart discards broker-local access tokens.

An independent operator can inventory older versions without reading payloads.
An audit changes nothing. An explicit bounded pass protects the newest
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
principals. The same key returns the completed summary. While the first writer
can still be alive it returns an explicit pending state and the time that is
left. After that it finishes the interrupted operation. A receipt can contain
row failures. A large replay may omit row details.

Each grant and its claim share a transaction, so finishing an operation grants
nothing twice. An override that is newer than the operation, or whose age is
unknown, stays and its row fails. A transaction error with unknown outcome
leaves the operation pending. A dry run makes no writes. Override-group batches
use per-scope IDs and bounded transactions, without a batch receipt that can
prove completion after a lost reply. Reconcile their affected scopes before
submitting outstanding changes.

## Developer and provider workflows

### `voice.native` Disclose native voice restrictions before rollout

A developer needs spoken interaction with an existing Antigravity conversation.
A gateway plan must disclose the loss of native dictation and voice even when
the gateway itself uses delegated OAuth. The same warning must reach the
client plan, enrollment bundle and connection instructions.

Enterprise Hub enrollment requires a supported OS, project ID and explicit
license location. Render the same enterprise-only settings for review and
deployment. Reject incomplete input before writing. Preserve any previously
reviewed file on conflict. Explain that the native path is outside AIPlex
quota enforcement.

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
continuous dictation cannot reuse the previous turn's completion. If a
second utterance first appears after Finish, cancel the pending completion
and wait for its own turn marker within the original deadline. Separate
the speaker's transcript from model audio, replies and tool requests. Only
explicit review and return of a finished prompt can write it to stdout,
once. Never put audio or transcripts in a usage record.

Record the same usage for text and binary Gemini Live JSON messages. Later
activity without a fresh snapshot leaves a lower bound. In the enterprise
journey, two sessions consume a two-request budget. The third must stop
before the gateway opens a provider connection.

### `budget.refusal` Tell the developer what prevented admission

The deciding transaction supplies remaining balance, required reservation,
what other calls hold and the limiting window. A caller can have money left and
still lack enough for the next request. Do not call money spent that is only
reserved. Show direct members the shortfall. Preserve parent privacy.
When a delay is available, recheck the balance then. Never invent a reset or
automatically retry a final refusal. Preserve the local reason across native
protocols and SDKs. A provider's own 429 retains its meaning. A successful
fallback carries no failed-route refusal metadata.

A replica that refuses because a newer policy has replaced its own says that the
call was not sent and when to try again: a rollout replaces it, too. A
quarantined binding stays closed until an operator acts, so it asks for no retry.

### `spend.reserve` Bound every feasible usage split

Check all applicable budgets together. Only combine mutually exclusive token
classes with a verified shared ceiling. For each currency use the largest
applicable rate in each group and round the total conservatively. Keep the
individual meter limits. Charge actual usage at the original individual rates.
Absent proof, retain independent ceilings. This is a local tariff guarantee.
Provider pricing and ceilings require independent qualification.

### `spend.settle` Account for one outcome once

A request aborted before dispatch releases its hold. A dispatched request
without conclusive usage retains its exposure across restart. An answer that the
provider documents as free releases its hold. Terminal
evidence binds the claim, model, pricing decision and counts. Identical
evidence replays cleanly. Conflicting evidence cannot replace it. A cache hit
or rejection keeps its terminal pricing decision when a receipt is completed.
Compare every transition against independent balances for gross spend, net
spend, tokens and requests using `FuzzQuotaSettlementHistory`.

### `spend.estimate` End a call without a final report once

By default such a call keeps its hold. When an operator lets it end by age, or
at once because the provider ended it,
book what the provider reported or, if that is larger, what the transferred text
suggests within the limit that admission reserved. Mark a meter without either
as unknown. The data of an image is no text. Show in every balance how many
requests were booked with an estimate. The booking is final. A report that arrives later is refused and
cannot charge the call again.

However a call ends, on whichever replica, and whatever that replica can reach
at that moment, the budget agrees with the provider: it holds the whole
reservation, or it has booked what the provider served, or it has booked an
estimate that says so. `FuzzCallEndings` ends generated calls in every way, kills
replicas and cuts them off from their database, and compares after every step.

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

Renewing one tenant fences its stale replicas, at once or after the handover that
the operator allows. During a handover old and new replicas share every counter,
and each call is priced by the policy that admitted it. No replica dispatches
under a policy whose handover is over. Preserve the other tenant's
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
so the operator can reconcile it before retrying. The embedded Console
can proxy its own API calls. It must never turn an access point URL into
a way to borrow the local developer's credentials.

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

Evaluate a tenant's access policy against source-qualified groups. Enforced restrictions narrow permissions. Audit mode preserves the
decision it observes. Reject self-approval and expired grants. Bind elevation
to the reviewed action and arguments, including across delegated steps.
A failed expiry write cannot extend the grant.

### `policy.content` Preserve inspection across protocol boundaries

Run the request hook chain once per routed request. A mask cannot hide a
denial. Streaming inspection must see content split over frames and remove
all copies of a redacted value in the supported format. A mask changes only the
strings of a stored memory value: its names and numbers are inspected, and
refused if they hold a secret. Times and serial numbers are no card numbers. A
dry run leaves no policy result in the ledger.

A shadow policy cannot change enforcement, token or money admission, or
settlement. An edit that omits the mode cannot promote it. Readers that ask
for enforcing results alone must never see a shadow decision presented as
enforcement. Reading either view preserves the original ledger evidence.

### `batch.models` Ask for the rights to every model of a batch

A batch needs the caller's rights to every model that it runs on. Take the
models from the bytes that the provider will read, the items of the body or the
lines of the uploaded file, and refuse what cannot be read. Keep the names with
the owner of the file and ask again at the create, because grants, policies and
the surface can change in between. One refused model refuses the batch. One
approval covers all models, and the create asks for it, because the upload of a
file runs none. Only a rule that looks at the operation, or that selects no
model, asks at the upload as well. Search every byte of a file once, bound the
number of its requests, and end the reading when the caller leaves.

### `agent.delegation` Keep delegated work attributable to the root

Reject cyclic chains. Bind each child to its admitted parent and charge
shared limits at the same decision. Preserve partial child outcomes when a
later step fails. Check authority again before provider dispatch. Deliver
A2A events incrementally and enforce task termination.

### `agent.protocol` Speak A2A without giving a task to another caller

Read each request one strict way, checked against a plain decoder, and refuse
a bad request or another caller's task before any credential or dispatch.
Judge a stream the same however its bytes are split. Keep task ownership across
a restart on SQLite; other stores are not restart-tested. AIPlex stores only who
owns a task, not its state or result, which stay with the agent.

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

### `tools.compose` Keep every read bound to the selected catalog

Generate one SDK for the caller's access point. A complete change replaces
the module. An ambiguous or partial listing leaves the last good file intact.
Reject a stale catalog before making a tool call. Compose only explicitly
read-only operations within the program limits. Each call must pass the
current policy and quota checks. Stop at the first failed dispatch and
do not replay earlier calls. [Run locally](mcp-code.md).

### `catalog.publish` Make the reviewed version the one consumers get

Concurrent publishers cannot replace an immutable skill version. Validate
agent dependency graphs before sharing. Evaluate tenant, visibility, version
pins, delegation and trust on each use. Reported analytics cannot establish
managed trust. Re-evaluate it after a digest change or quarantine.

### `trust.quarantine` Let nobody lock an agent for the others

Count against a version only what it failed itself. A refusal by AIPlex, a mistake
of a caller and an error class that nobody has judged say nothing about it. One
person cannot lower the tier of a version for the others. Only an operator or
the judgement of several people quarantines it. The record says why, and an
operator can end it for every kind that can be quarantined. If a quarantine changes after
a clear has read it and before the clear ends it, the newer decision holds and the clear
fails with its reason.

### `workspace.evidence` Distinguish stored facts from unverified reports

Enforce namespace visibility, revision, capacity and expiry on shared memory.
A conflicting write cannot silently replace a newer value. An entry belongs to
one namespace and not to its ID: the next owner of the ID reads none of it. A
delete that stops halfway can be repeated, and nobody waits for one that takes
long. An unsigned workspace report stays unverified. Preserve unknown run
effects for follow-up and keep other tenants' evidence private.

## Delivering a model response

### `request.ownership` Check the caller again for each operation

Knowing a task, response or history ID never grants access, on any route that
reaches the agent or model. The first caller whose request goes out keeps the ID
at that agent, through every connection with its address, also when two call at
the same moment on two replicas. Check ownership before forwarding a request,
and refuse it when the owner cannot be read. An operator who saves the model
surface or the agent connection again changes no owner. A WebSocket upgrade
cannot pre-authorize every subsequent operation. Check each new response against
the caller and access point. Bound the state retained for completed responses.

### `batch.settlement` Wait for complete batch results

Accepting a job is separate from observing its billable results. Keep holds
until each result has a supported outcome, even if the replica that sent the
job is lost right after the provider accepted it. No hold of an accepted job
ends by age. The address of the results in a batch leads back to AIPlex: a client
calls it with its own credential, and results that it fetches elsewhere settle
nothing. Re-reading identical evidence cannot add a second charge.
Conflicting counts or malformed files block settlement. A corrected result can
complete the original attempt.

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
even when usage recording is disabled. How the quota attempt of a failed call
settles changes neither the verdict nor the answer to the caller. A settlement
that fails can hold back a complete answer. It never replaces a failure.
While the breaker of a model's only backend is open, refuse its calls before
quota admission and before anything is sent, and say when to try again. A rate
limit of the provider, a caller that leaves or a refusal of AIPlex opens no
breaker. Each failed probe keeps the breaker open longer. The `2xx` response
head of an HTTP probe lets the other calls through. If its answer breaks off
before another call has ended well, the probe has failed. A probe that opens a
WebSocket session lets the others through as well. Any other opened session only
makes up for sessions that did not open. How a session ends carries no health
verdict.

### `upstream.failure` Say how an upstream call ended

Wait for an upstream as long as the operator allows. Limit connecting, the wait
for the response headers and every other call separately. A model that takes
minutes to answer is no reason to wait minutes for a dead host or a token.
When a limit passes or the connection is lost, say which it was and whether the
request was sent: to the caller in the status, code and message, to the operator
in one log line and the ledger. Never put an address, a prompt or the text of
the transport into an answer.

Give the same answer with and without quota. The provider's own error reaches
the caller unchanged, however its settlement ends. A repeat is safe only if no
attempt of the call obtained a connection. Otherwise say that it can run and be
billed twice, also when the answer arrived and AIPlex holds it back. A caller
that has left is no failure of the upstream.

### `stream.completion` Require the provider's actual completion sequence

Feed the same ordered events through any transport split. Keep usage and
protocol completion separate. A message needs its start, terminal delta
and stop in order. Bedrock metadata alone cannot close a generation. A
media completion belongs to its operation and must be counted once.
Malformed or contradictory data cannot upgrade earlier partial counts to
final usage. A controlled stream withholds the success tail on failure.
An advisory relay may already have delivered bytes. Bound retained frame
storage. Preserve native bytes and event IDs while sharing decoded events
across readers. A reused buffer cannot change an earlier decision.

A broken stream must not end like a complete one, wherever it breaks. Answer
with a status before the first byte. After it, send an error event in the
caller's protocol and break the transfer, once the attempt, the ledger record,
the route outcome and the audit entry are written. Deliver a complete answer whose usage is
missing or incomplete once the attempt is recorded as unknown, and keep its
hold. If that cannot be recorded, withhold the answer and tell the caller not
to repeat the call.

### `stream.disconnect` Stop reading when delivery fails

While the caller blocks, bound upstream reads. A failed write or flush ends
delivery, even when the next upstream read would return EOF. Finish the
lease once. Release a provably undispatched reservation. Preserve unresolved
provider work after dispatch and let recovery use the original claim.

A failed write says the same as a cancelled request: the caller has left. Record
that on the unknown attempt of every plane, so that one setting covers them. A
deadline that passed or a provider that broke off is no such sign.

Include the last translated event in the delivery result. If the provider
finished but the client never received that event, keep the verified usage
and record a client disconnect. If the provider connection broke after a
stop marker, suppress the translated completion and retain only partial evidence.

Settle each response of a session by the usage that the provider reports for it,
whether it was completed, cancelled or failed. When a session breaks off, keep
the usage reported so far, and who left.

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

### `task.verification` Protect the final check and preserve the receipt

For a [managed read task](mcp-task.md), bind the retry key to one verified
caller, access point and program input. Concurrent retries can observe the
same task. Only its creator can dispatch. Check both expressions and any
reviewed dependency pin before the first call. Each phase must read live
evidence through the gateway. A false verifier fails the task. Missing
evidence leaves it incomplete.

Check ordinary limits and the task total together. Work must also fit the
total minus the verification reserve. The verifier draws once from the
total and can still be refused by a shared limit. After an interrupted
dispatch keep its hold until terminal evidence arrives. A restart or
lost reply must never turn a receipt lookup into another execution.

### `quota.capacity` Keep shared limits consistent under contention

Apply every matching limit together. Preserve the shared counter across
model aliases and the configured civil window across daylight saving time.
Wait for every limiting rate bucket. A denial cannot spend scheduling credit.
A late abort cannot revive an expired loan. Return shared concurrency only
once when its last owner finishes. A call that the provider ended returns its
places even if its usage is unknown. A place that nested calls still share goes
back with the last of them. A call that its caller, a time limit or AIPlex
ended may still run, and keeps its places. Use the same immutable policy generation
to decide which access points and meters apply. A changed input or exported
copy cannot change that decision. Reject stale generations before dispatch.
Prefer the matching access point over an authorized payer route. Reject
ambiguous wildcard overlap and uncovered operations. On PostgreSQL, calls
that share a counter wait for each other in the order in which they came.
Other tenants and calls without a shared counter do not wait.

### `rate.caller` Hold one limit for a caller on every replica

Count requests per verified caller and route class. Replicas that share a
database share the count. When the database cannot count, each replica goes on
from the highest count it knows. The limit is never lifted, and an operator can
see the fallback. A request without a verified identity writes nothing to the
database. A refusal says when the window ends, and costs the other callers
nothing: it reads no roles and leaves no audit event. What a client reads before
it signs in is not limited.

### `recovery.settlement` Let only the current worker publish a result

A provider read can outlive its lease. Check the owner and generation in
the transaction that accepts the first immutable evidence. A superseded
worker leaves the hold untouched. Verify both attempt and evidence digest
before processing a recovery index entry. Inconsistent entries keep their
exposure visible and cannot consume a different attempt. Accept evidence and
settle it in one transaction. If the settlement cannot commit, keep the
evidence and settle it later. After a crash or a lost reply, resume from
durable evidence without dispatching or charging twice. If the store is out of
reach when a call ends, tell it how the call ended when it is back. Calls of a
replica that is gone become unknown. They keep their hold until evidence or an
operator releases it.

### `capacity.lanes` Keep operators and connectors working under load

A signed-in caller without a role must not be able to take the request slots
that operators, connectors and internal callbacks need. The lane of a route
follows its access class, so a new route gets its lane with its policy entry.
Within the other lanes one caller leaves room for the rest. The calls it has
running do not keep the ended ones from being settled. A body that stops
arriving gives its slot back. Prompts that are too large together for the memory
of a replica are refused, because a replica that runs out of memory ends all its
calls. The refusal reaches a client that sends its whole prompt before it reads.
Every refusal is retryable and names its lane in the metrics.

### `capacity.fetch` Share one fetch, and not the fate of one caller

Callers that need the same saved limit, token or key at the same moment share
one fetch, and one expiry leads to one fetch. It belongs to all of them. When
the caller that began it leaves, it goes on for the others. When it fails or
panics, they get an error, and the replica goes on serving. It ends after a
time limit of its own. A caller that leaves stops waiting.

### `recovery.configuration` Resume reads and writes at the right revision

Two editors of one revision get at most one winning write. Revalidate
dependencies and use fresh state when the store retries a transaction.
Keep tombstones and page cursors scoped to their tenant. Stop on repeated
cursors or a cancelled traversal instead of duplicating rows. A cancelled
watch stops issuing requests. Reading, exporting YAML and applying it again
must preserve scalar types and the full revision, including above 2⁵³.

### `recovery.copy` Replace a database completely or not at all

Open the source of a copy for reading only. Refuse one that is missing, empty,
of another program, at another schema version or with text that the target
cannot store, before the target changes. Compare the copy with the source in
the transaction that replaces the target, and fail when the source changed
meanwhile. Every table is either copied, derived or named as left out, and so
is every kind of quota record in a copy of the configuration. A new one cannot
be forgotten. The target keeps its quota decisions only while another policy or
host configuration is active there. An export says what its bundle holds and what
it does not. An import can be repeated until it is complete, and an access point
that waits for the rest admits nobody.

### `recovery.modules` Keep independent capabilities available

An unavailable required dependency makes its consumers unready. Isolate slow
modules from healthy independent ones. A startup deadline cannot stop the
worker it started. If cleanup fails, keep the dependencies needed for retry.
During shutdown, close admission before draining in-flight work. Surface
a timeout and report unresolved attempts. Then store and send everything that is
still held side by side and within one time limit, so that a destination that does
not answer costs the others nothing.

### `deployment.apply` Show what actually happened to infrastructure

A preview has no applied state. Bind approval to the exact plan and journal
the action before execution. An ambiguous external result requires
reconciliation before another attempt. Preserve failure and cleanup inventory
on cancellation. If a deletion fails, try the remaining resources. Later
successes cannot erase the failure or mark the deployment terminated.
Never report success when persistence or cleanup failed.

### `governance.apply` Keep external changes single-use

Bind a saved plan to its provider and revision. Reject provider drift before
writing. Concurrent applies can claim only one external action. Missing a
receipt after the action requires reconciliation. Exercise AWS, Entra and
Google adapters with local responses and no external side effects.

## Explaining outcomes

### `audit.record` Keep the record of every change

Answer a change after its audit event is stored, however many changes run at
once. The events of refused requests and of calls are stored behind them, in
batches, so that a flood of refusals neither delays a change nor takes the
database from other callers. An outage of the store delays events, and one that
the store rejects does not take others with it. Count every event that is lost.
A request that no operator route received leaves none.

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

### `routing.simulate` Give a simulation the answer of the call

A simulation runs the checks of a live call, for the plain and the streaming
request. It names the error code that the caller would get, also behind a route
that ends at the first refusal. A new refusal belongs where simulations look.
The simulation spends nothing and sends nothing to a provider.

### `alerts.delivery` Repeat an alert until the webhook accepts it

A state that lasts, such as evidence that expired, reaches each webhook once
for all replicas and restarts. It is offered again until the webhook accepts
it. A state that gets worse is an alert of its own. An alert about a single event
is sent again when a later attempt can succeed. When it cannot, log the reason and count the loss. Attempts share one
event ID and a later occurrence has another. Each attempt uses the webhook as it
is saved at that time. One receiver that is slow or refuses delays no other one.
Neither the address nor the signing key reaches the log.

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
| A developer shares three requests across a model, a tool and an agent | Record usage once per plane for the same developer. Refuse a fourth request before it reaches the agent. | `quota.capacity`, `budget.refusal`, `usage.reconcile` and the shared model, tool and agent journey |
| A grant rotates and the broker exits before cleanup | Preserve the current grant. Recover the missed retirement, or stop before a further exchange. Audit older versions without reading credentials. | `session.refresh`, `session.recovery` and the lost-cleanup mutations |
| A spoken request is interrupted | Stop playback and upstream work. A second utterance needs fresh completion evidence. Refuse an exhausted session before opening a provider socket. | `voice.session`, `stream.disconnect`, `budget.refusal` and the voice journey |
| An administrator loses a write response | Keep the grant ID, reload the committed tenant record and bind the next edit to the new revision. An incomplete body cannot appear as an empty list. | Console `budgetAdjustments.test.tsx` and `tenant_write_recovery.test.tsx` |
| A run stream drops during a session switch | Continue polling an active run, merge events by sequence and discard all late results from the previous session. | Console `run_stream.test.tsx` and the browser journey suite |
| A client reaches the budget boundary | Agree on refusal, retry and remaining balance across CLI, Go, Python and TypeScript. One admitted request reaches the provider. The refusal sends none. | Shared SDK error fixtures and `make cross-client` |
| An operator changes a scope | Match the shared scope vectors and account for every declared difference. Retire obsolete exceptions. Preserve a denial when reporting it fails. | Rust `scope_vectors.rs` and `denial.rs` |
| An operator upgrades a deployment | Preserve settings, tenant checks and settled spend across replacement. Handle competing writers at the backing store. Verify the previous chart can be restored before activating new fields. | Version skew suite, PostgreSQL transaction tests, Firestore emulator and Helm upgrade job |

## Scope of the evidence

Run `make behavior` on Linux with a populated Go module cache to execute
the selected Go witnesses. Generated SQL, shared sandbox types,
the embedded Console and the API entry point are exercised through their
consumers. Tests, fixtures, contributor tools and examples are outside the
runtime package inventory. New packages need a contract and a witness.
New directories directly under `sdk`, `deploy`, `integrations`, `contracts`
or `formal` need a boundary entry with a CI job and witness file, or an
explicit unverified check. Register other new surfaces during design review.

The same check validates references to separate suites. It does not run
the release journeys, mutations, foreign runtimes or infrastructure jobs.
Check their own results. Packaging a client or proving an SDK refusal
cannot prove production routing. Check external inventory entries such as
Ory sign-in, Cloud Build and managed browser enrollment on the target
deployment. Never promote a planned check to a passing result.

Run `make certify BINARY="$PWD/bin/aiplex"` to exercise the release binary
with loopback issuers, providers, client files, mixed workloads and restarts.
With the v2.2.0, v1.6.0 and v1.5.0 commits available locally, run
`bash tools/qualification/version-skew.sh` for all three baselines. To select
one release, pass its tag as the argument. Check both upgrade orders and
rollback on the original database. Read [compatibility](compatibility.md) before activating new fields.

CI separately checks Console workflows, SDK wire fixtures, the Rust
authorization service, SQL adapters and deployment manifests. For actual
deployments, qualify identity, storage, provider limits and pricing using
the [production checklist](production-qualification.md).
