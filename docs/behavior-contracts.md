# Behavior contracts for delegated sessions and spend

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
Verify the version returned by the store. Only a committed successor authorizes
retiring the immediately preceding version of that same session. Never guess
from a later read of `latest`. Retrying a failed deletion finishes cleanup
behind the existing tombstone. Inventory older versions separately.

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

## Scope of the evidence

The required checks use local doubles and storage fixtures. `make e2e`
exercises the real binaries. The Console suite exercises the application
against simulated HTTP responses. All three SDKs consume the same refusal
fixtures. For real deployments, qualify the identity provider, storage
permissions, provider limits and price book separately using the
[production checklist](production-qualification.md).
