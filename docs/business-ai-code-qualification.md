# Qualify native Business AI Code spend

With native token tariffs, AIPlex reserves gross USD against both the developer's
budget and the shared budget before each generation. Included calls count from
the first request. Track subscription usage and marginal invoice charges separately. Google's [single-user quota limit](https://docs.cloud.google.com/gemini/enterprise/docs/configure-pay-as-you-go-usage-above-quota)
covers only the included pool. Check whether paid overages can start when that pool runs out.

**If a hard upstream cap is required, block generation until you can prove
both checks below.** Keep unverified experiences out of `native_tariffs`.
The [native configuration example](business-ai-code-spend.md#reserve-a-weekly-allowance-per-developer)
uses synthetic prices and bounds.

| Check | Required evidence for each provider call |
| --- | --- |
| Before dispatch | The hold covers the maximum possible gross charge. All settled debits plus outstanding holds fit each applicable budget. |
| Before releasing funds | The final debit covers the actual gross charge and fits the hold. Keep the hold when usage is uncertain. |

## Verify one experience

1. Map the verified principal and exact `aicode.experience` to the billing
   account, project, region, model, service tier and SKU IDs. Record the plan,
   overage setting, price units, effective dates and evidence for any discount.
   Pin a price revision that covers every reachable tier. Exclude promotional
   credits from gross spend.
2. Obtain enforceable bounds for the full prompt including server-added
   context, cache reads, all candidates and reasoning. A requested output
   length or observed maximum cannot establish this bound. Exclude any
   separately billed work the four meters cannot cover, including cache writes,
   storage and tool use. Recheck these assumptions when the service changes.
3. Route every attempt through [enforced egress](enforced-egress.md). Require
   a fresh admission for retries and fallback. Use a shared durable store.
   Test concurrent admissions, replica failure, restart and settlement across
   a budget reset. Verify that holds survive and settle in the original window
   at the original prices.

## Reproduce a weekly USD 0.20 allowance offline

Run these simulations and tests from the repository root. All bounds and
prices are illustrative.

```sh
go run ./tools/qualification/baic --allowance-micros 200000
go test ./tools/qualification/baic -count=1
go test ./internal/api -run '^TestBAICNative' -count=1
```

In the hypothetical 8,000-token example, each column has an independent
reservation bound. Settlement counts each cached token once.

| Measure | Uncached input | Cache reads | Output | Thoughts |
| --- | ---: | ---: | ---: | ---: |
| Micro-USD per token | 1.25 | 0.125 | 10 | 10 |
| Reserved tokens | 8,000 | 8,000 | 1,024 | 1,024 |
| Settled tokens | 1,000 | 3,000 | 300 | 200 |

A hold of USD 0.031480 permits six outstanding calls. Each illustrated
settlement costs USD 0.006625 and releases USD 0.024855. After 26 identical
serial calls, the remaining USD 0.027750 cannot cover the next hold.

**Why verify the refund?** Suppose the provider charges all 4,000 input
tokens at the full rate. Each call still fits its hold, but 26 calls cost
`26 × USD 0.010000 = USD 0.260000` while AIPlex debits USD 0.172250.
If cache eligibility is uncertain, price reads at the full input rate
when that rate is a proven upper bound.

## Investigate uncertain usage

Check `aiplex quota unknown` and `aiplex quota attempt <id>`. For native
token tariffs, an HTTP refusal alone leaves the hold in place.
[Failed calls can report nonzero tokens](https://docs.cloud.google.com/gemini/enterprise/docs/ai-developer-tools-metrics).
A 429 with complete usage can settle. Interruptions, server errors, nonzero
tool-prompt or cache-write counts, billed tool calls and unexplained totals
leave exposure unknown.

Verify that `prompt + candidates + thoughts` equals the authoritative total.
Missing thoughts can count as zero only when prompt and candidates
explain that total. Missing cache counts charge the full input rate.
Pause the experience on any bound violation, including a full prompt above
its limit even when the split counters fit. Resolve individual holds through
[reviewed terminal reconciliation](quotaplex-administration.md#reviewed-terminal-reconciliation).

## Compare independent evidence

Start with existing redacted records. Before paid calibration, obtain approval
for a worst-case amount and call count in an isolated project. Use one test
principal, experience and price revision. Stop on missing evidence or a
discrepancy. Never retry a possibly billed request to replace missing data.

Match local attempt IDs to verified provider request IDs. Check model identity,
token counts and quota classification independently. Google's [third-party
logging guide](https://docs.cloud.google.com/gemini/enterprise/docs/ai-developer-tools-track-token-usage)
shows how multiple requests share a trajectory. Verify log coverage for the
actual experience. Use the [per-attempt comparator](production-qualification.md#compare-billing-evidence)
only with a reliable mapping.

For aggregate billing data, isolate one paid cohort in one project, region
and UTC interval at a single price revision. Verify
SKU quantities and gross USD list prices before credits. Keep included and
unknown usage separate. Run the synthetic example, then substitute reviewed
files in the same formats.

```sh
python3 -B tools/qualification/baic/reconcile.py \
  --quota tools/qualification/baic/fixtures/attempts.jsonl \
  --batch tools/qualification/baic/fixtures/batch.json
python3 -B -m unittest discover -s tools/qualification -p 'test_baic_reconcile.py'
```

For identical rates and counters, rounding each of `n` calls up to a micro-USD
can exceed rounding the aggregate up by at most `n - 1` micro-USD. Use exact
amounts and this rounding convention only. A match checks aggregate consistency.
It cannot establish export completeness, attribute invoice charges to a
developer or justify releasing an individual hold.

## Portal safety buffer

Trigger a portal stop no later than `budget - r × D - E`. Use upper bounds
for the new spend rate `r` in USD per second including bursts, the total
detection and enforcement delay `D` in seconds, and outstanding exposure
`E` in USD excluded from `r × D`.

For example, two outstanding holds add USD 0.062960. At USD 0.001 per
second and a 30-second delay, stop by USD 0.107040. If the threshold is
nonpositive, block from the start. If any term is unbounded, use the portal
only as a backstop. [Cloud Billing exports](https://docs.cloud.google.com/billing/docs/how-to/export-data-bigquery-tables)
carry no guaranteed delivery latency.
