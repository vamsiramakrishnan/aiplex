# Decide what happens when Antigravity runs out of credits

Keep developers working up to a dollar limit, or stop generation. Set the rule once for a tenant. AIPlex checks it before both managed model dispatch and native Business AI Code egress admission.

A Google subscription and an AIPlex allowance answer different questions. Google decides whether a request can run and what it bills. AIPlex decides whether to send it. An HTTP 200 can include paid overage. An HTTP 429 can be a rate limit. Neither response establishes a remaining credit balance.

## Choose a policy

Set `business_ai_code` on the relevant `host.tenants[]` entry in [the QuotaPlex deployment file](quotaplex-integration.md). This is separate from `surface.business_ai_code`, which describes the upstream connection. Omission preserves existing behaviour.

| Situation | Tenant setting | Decision |
| --- | --- | --- |
| No paid usage approved, provider terms uncertain | `{"mode":"blocked"}` | Refuse generation. Keep licence, configuration and quota lookups subject to their existing grants and request controls. |
| Administrator has confirmed that Google overage is off | `{"mode":"included_only"}` | Require a managed Google first-party model on the same billing project with `billing_mode: "included_pool"`, no overage and unambiguous model coverage. Deny native egress, unknown, paid and mixed tiers. |
| Provider settings unknown, mixed or paid, with explicit spend approval | `{"mode":"budgeted","budget_id":"engineering-baic"}` | Reserve a positive gross USD amount on **every** generation, including the first. Deny missing, zero or unknown prices. |

If you cannot verify the Google settings, use `blocked` or `budgeted`. An operator's declaration of included billing cannot enforce Google's overage setting. Change the tenant policy before enabling overage at Google. AIPlex never creates a Google entitlement, changes the subscription or infers permission to spend from a developer's token.

## Set a gateway allowance for each model class

On the Antigravity Enterprise Gateway path, configure a shared tenant budget
and separate weekly `per_principal` gross USD budgets with explicit model
selectors. Make the selectors disjoint and test every approved alias against
the intended class. A tenant budget alone cannot guarantee a per-class cap.
Align the window anchor and grant expiry with the subscription's reset time.

1. Check both generation operations with `--expect-baic-version`. Verify model
   version, cache-write billing, tool charges and reasoning usage for each
   provider. A substitute model only tests routing and the local accounting path.
2. Size each class for concurrent holds. A developer with a positive balance
   can receive a 429 when the next maximum reservation exceeds that balance.
   A cancelled call [keeps its reservation](quotaplex-integration.md#calls-without-a-final-usage-report)
   until it is settled, also in the tenant budget that everybody shares.
   Use the [denying budget and its amounts](budgets.md) in the portal, even
   when the separate subscription-wide usage feed still shows headroom.
3. Use a stable grant ID per approved top-up. Keep the emergency stop on a
   [separate requests budget](../examples/baic-portal/README.md). Changing a
   base allowance preserves grants and leaves their expiry intact.
4. If supported by verified provider evidence, enable
   [combined token bounds](model-metering-profiles.md#combined-token-bounds-for-business-ai-code).
   Review the [expiry and overrun procedure](quotaplex-integration.md#respond-to-an-overrun).
   Leave both options off for an unverified provider.
5. Check [delegated consent](identityplex.md#recover-a-delegated-session)
   and [session storage](gcp-permissions.md#delegated-oauth-session-storage)
   before directing developers to the gateway. Test the next request on a
   different replica after a block, grant or revocation.

## Cap native usage without changing sign-in

Keep the developer's Google sign-in. Route **every** Business AI Code (BAIC)
generation through the [egress processor](enforced-egress.md#envoy-egress-bridge-for-native-client-sign-in)
and block direct access. Native mode leaves the upstream token and model in
place. It lets the client keep calling `fetchConfig`. AIPlex cannot make a
client issue a missing configuration request.

Choose the control you can substantiate.

| Available evidence | Action |
| --- | --- |
| Your portal sees the authoritative USD total | [Block or release one user](../examples/baic-portal/README.md) with a revision-checked adjustment. Keep the existing durable backstop. |
| You can bound the cost of any single call | Use a conservative fixed USD price per request with `budget_id`. Every successful call costs the same locally. |
| You have independently verified enforceable token maxima and rates for the exact native experience | Use the native token tariffs below. Every generation reserves its maximum, then settles to measured usage. |

One prompt can generate several provider calls. Each call can spend money.
A request cap counts each admission separately. A token or USD cap accumulates
the usage of those calls, including additional calls in the same turn.
No part of this policy infers remaining credits, the project's effective
billing tier or an invoice from the response.

### Reserve a weekly allowance per developer

Follow the [native spend qualification runbook](business-ai-code-qualification.md) before enabling a real dollar ceiling.

The [complete example](../examples/baic-native/quota.json) uses **synthetic
prices and bounds**. Replace both before enabling traffic. It includes a
control binding to load the example. Preserve the other managed bindings
required by your deployment.

1. Enable `quotaplex` in `AIPLEX_MODULES` and set `AIPLEX_QUOTA_FILE` as
   described in [managed execution](quotaplex-integration.md#enable-an-explicit-deployment).
   Use a shared durable quota and resource store.
2. Bind each caller to a verified principal with fresh, source-qualified
   groups, issuance and expiry. Use an [approved identity service](egress-identity.md).
   The access token sent to Google cannot by itself prove the user's groups
   or [which executable made the call](business-ai-code-process-verification.md).
3. Create two gross USD budgets for the same verified cohort. This example
   sets a USD 250 monthly ceiling across engineering and USD 0.20 per person
   per week. Adjust the anchor to your actual UTC reset boundary.

```sh
aiplex budgets create paid --group engineering --provider google-businessaicode \
  --unit cost --currency USD --metering-basis gross --amount 250 --window month
aiplex budgets create person --group engineering --provider google-businessaicode \
  --unit cost --currency USD --metering-basis gross --amount 0.20 \
  --partition per_principal --window 168h --anchor 2026-01-05T00:00:00Z
aiplex budgets status paid
aiplex budgets status person
```

4. Set `business_ai_code.mode` to `budgeted`. Set `budget_id` to `paid`,
   `principal_budget_id` to `person` and add one `native_tariffs` entry per
   approved `aicode.experience`. Match its local `model_version` and provider
   `google-businessaicode` in exactly one applicable USD price book. This
   version selects a rate. It makes no claim about Google's reported version.
5. After upgrading all API replicas, start **every** processor with
   `--require-baic-token-budget` or `AIPLEX_EGRESS_REQUIRE_BAIC_TOKEN_BUDGET=true`.
   Use buffered requests without trailers. An API that cannot confirm the
   reservation cannot authorize generation. The server also applies configured
   tariffs when a processor omits the flag. Keep evaluate and settle endpoints
   private to the trusted bridge. A caller must never supply its own usage
   evidence.

The same transaction reserves both required budgets and any matching token,
request or team limits. The two required budgets must each own their counter
and deny unknown prices. Missing membership, a winning override that removes
a required draw, an unlisted experience or insufficient funds stops the call
before dispatch. A provider or model filter alone does not enroll anyone.

### How much can one call spend?

The four bounds cover the entire prompt at the uncached rate, the maximum
cache reads, the maximum candidate output and the maximum thoughts. They are
positive operator-provided ceilings. AIPlex does **not** impose them on
Google. Verify all four against enforced upstream or trusted ingress limits,
including extra candidates and reasoning. A caller's requested output length
is insufficient. A request whose full reservation exceeds the remaining
allowance is denied, even if the eventual response might have been cheap.

The example reserves 100 tokens in each category at 4, 1, 3 and 2 micro-USD
per token, or USD 0.001. For a final count of 20 input including 7 cached,
3 candidates and 81 thoughts, total 104, settlement charges
`13×4 + 7×1 + 3×3 + 81×2 = 230` micro-USD. It releases USD 0.000770.
Cache reads count once. A missing cache count charges all input at the
uncached rate, which must cover the cached rate. Missing thoughts can count
as zero only when prompt plus candidates exactly explains the total.

| Outcome | Accounting |
| --- | --- |
| Native token tariff, HTTP 4xx without complete usage | Retain the hold. Status alone cannot establish zero cost. |
| Native token tariff, HTTP 4xx with complete usage | Debit the verified cost and record the failed status in the ledger. |
| Disconnect, server failure, missing breakdown, unsupported charges or unexplained total | Retain the hold. Investigate with `aiplex quota unknown` and [review terminal evidence](quotaplex-administration.md#reviewed-terminal-reconciliation). On a managed route the developer sees a stream that broke off fail ([access points](access-points.md#response-headers)), gets a complete answer whose usage is missing or incomplete, and does not get one whose usage contradicts itself. |
| A verified counter exceeds its bound | Record actual usage and flag an overrun. Pause this experience and correct its bounds. The cap can be exceeded. |
| No enforceable maxima, incompatible usage format or unverified rate | Keep the model out of the tariff list. Use the portal decision or block generation. |

For a portal-based stop, allow for observation lag, decision delivery and
all calls already admitted. Multiply the maximum spend rate by the upper
bound on detection and delivery time, then add outstanding exposure.
If any term is unbounded, an early threshold cannot guarantee a hard cap.
See the [USD 0.20 example](business-ai-code-qualification.md#portal-safety-buffer).

With a tenant BAIC spend policy, matching partition adjustments are read
directly on each admission. A committed decision needs a read-after-write
consistent store. Changes to group membership, budget definitions and
already-running calls have separate timing.

### Check the gateway option first

A delegated gateway may require long-lived user credentials. Use native
egress if that custody or loss of client configuration controls is unacceptable.
Do not forward user tokens through an unapproved gateway. For approved managed
routes, [check the client alias and both model-version pins](access-points.md#check-a-business-ai-code-gateway-alias)
before the first paid call. A verified provider version must come from an
independent source. A real mismatch can leave a quarantined binding and an
open hold. Correct the binding in a new policy generation. Reconcile the old
attempt only with valid evidence for its original plan. Never invent a model
version or force a refund.

## Continue on an approved paid backend

For a [managed route](reliability-and-routing.md), put a Business AI Code surface first and an independently authorised Vertex surface second. Assign a request or cost allowance to the primary surface. For a seven-day window, use `--window 168h --anchor` with the actual UTC reset boundary. Set a separate cap on the alternative.

```bash
aiplex budgets create engineering-vertex --group engineering \
  --surface vertex-paygo --unit cost --currency USD \
  --metering-basis gross --amount 100 --window month
```

Set the tenant's `business_ai_code` to the following when the primary is confirmed included-only.

```json
{"mode":"included_only","fallback_budget_id":"engineering-vertex"}
```

For an uncertain primary use `budgeted` with both a primary `budget_id` and a distinct `fallback_budget_id`. Configure both price books and route grants. The following access-point routing fragment permits a provider 429 or a local quota refusal to select the next backend. To accept only local quota refusals, omit `on_rate_limited` and retain the empty `on` list.

```json
{
  "strategy":"priority",
  "retry":{"max_attempts":1},
  "fallback":{"on":[],"on_quota_denied":"next_backend","on_rate_limited":"next_backend"}
}
```

All non-Business AI Code backends on a protected mixed route require the fallback budget, including when ordering or an open circuit breaker skips the primary. Omit the fallback budget to refuse them. Apply an overall developer budget across both surfaces if an individual limit must stop both. Restrict direct access to alternative surfaces separately. The client must use a supported wire and the managed upstream still requires its configured credentials and tier.

## Roll out and verify

Upgrade all API replicas, egress processors, schedulers and configuration writers before activating the new policy. Increment the policy revision and supply the previous digest. Keep the same budget ID, currency, basis, partition and window when changing the amount. Changing the counter shape starts a different balance.

Read `active.digest` from `aiplex quota policy` with `aiplex:quota:read`.
The admin role alone does not grant this. Use that digest for
`host.tenants[].expected_digest`. Preserve the unit, billable flag, scale
and currency of every existing meter. Add new meters under new IDs. Check
the candidate **policy** with `aiplex quota policy-validate policy.json
--expected-digest "$ACTIVE_DIGEST"` and `aiplex:quota:simulate`. This checks
the policy only. Validate the entire host file in staging before switching
traffic. If another writer wins, read the new active revision and review
the changes before retrying.

After activation, run `aiplex access-points simulate ACCESS_POINT --model ALIAS
--expect eligible` for each alias. It applies the bindings, limits and budgets of
the active policy to a sample request and names the error code when a call would be
refused.

Deploy redundant identity, processor and API instances close to the shared
stores. Keep the last working configuration serving while you check readiness.
Probe allowed and denied traffic on each replica. Measure p50, p95 and p99 for
identity, evaluate, upstream and settle separately. Test loss of an instance
and of a store. Never route around a failed check. Keep TLS inspection limited
to approved endpoints and verify every supported client, including streamed
requests. Decide routing before the first body byte can leave the proxy.

Run the local tests without credentials or paid inference.

```bash
go test ./internal/api ./internal/apiserver -count=1 -run 'Test(BAIC|RoutedBAICToVertex)'
go test ./pkg/egresscallout/... ./cmd/aiplex-egress-extproc ./pkg/envoylite -count=1
PYTHONPATH=sdk/python/src python3 -B -m unittest discover -s examples/baic-portal
```

Check the first successful exchange, a second call while the first holds the full budget, a rejected call, an interrupted stream and a grant refusal. Confirm the allowed upstream count and the remaining balance. Before rollback, pause traffic, drain reservations, reconcile unknown attempts and retire the new settings under a new revision. Keep network restrictions in force. An older deployment cannot enforce these controls.
