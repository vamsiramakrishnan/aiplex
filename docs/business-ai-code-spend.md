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

## Cap native usage without changing sign-in

1. Keep Google's normal sign-in. Enforce the [egress path](enforced-egress.md#egress-callouts-evaluate-and-settle) for every relevant host and block direct access. Bind a verified identity to each developer. To restrict access to approved Antigravity builds, deploy [process verification](business-ai-code-process-verification.md).
2. Choose a conservative per-request tariff in the QuotaPlex price book. Native egress reserves one request, so a token-only tariff cannot fund this path. Use a managed model binding with trusted token bounds if a per-call ceiling cannot cover your request sizes. The internal tariff measures exposure. Compare actual charges with provider reporting.
3. Create the shared budget and any narrower team or developer limits. For example, allow engineering up to 250 USD a month across the protected provider.

```bash
aiplex budgets create engineering-baic --group engineering \
  --provider google-businessaicode --unit cost --currency USD \
  --metering-basis gross --amount 250 --window month
aiplex budgets status engineering-baic
```

4. Set the tenant to `budgeted` with `budget_id: "engineering-baic"`. Apply the next quota policy revision. A missing membership match, an override that removes the required budget, an individual partition, or `allow_and_flag` blocks dispatch. All matching limits apply atomically. A discount cannot lower the gross reservation.

Native egress cannot establish the effective billing project from a saved surface, even when the URL matches. It keeps the developer’s provider, destination and credentials. Native egress forwards model names unchanged. A per-model allowance requires the actual model to resolve to the saved backend model. If Google refuses the request, the developer sees that refusal. A confirmed pre-processing rejection frees the money hold. An interrupted response with uncertain usage retains it for [reconciliation](quotaplex-administration.md). AIPlex cannot redirect an encrypted tunnel or switch an existing Google sign-in to a different billing account.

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

Run the local tests without credentials or paid inference.

```bash
go test ./internal/api -count=1 -run 'Test(BAICSpend|BAICProcess|RoutedBAICToVertex)'
```

Check the first successful exchange, a second call while the first holds the full budget, a rejected call, an interrupted stream and a grant refusal. Confirm the allowed upstream count and the remaining balance. Before rollback, pause traffic, drain reservations, reconcile unknown attempts and retire the new settings under a new revision. Keep network restrictions in force. An older deployment cannot enforce these controls.
