# Price sync from a Google Cloud billing account

`aiplex usage prices sync` reads the prices a Google Cloud billing account pays for the
SKUs of one service, and writes them as ordinary [`model-price`](usage-ledger.md#prices)
resources. The prices come from the Cloud Billing **Pricing API** (`v1beta`), which
states the account's own prices: contract prices where the account has a contract,
list prices otherwise.

The hard part is not reading prices. A Google SKU is described only in text
(for example "<model> Input Text Tokens"), and that text has to be turned into a model id and a
ledger meter. The sync keeps that link in a **mapping file** that you review and check in
to your own repository. A model can draft entries for the file, but only entries a person
marked `accepted` are applied, and every price passes deterministic checks first.

## Run it

```bash
gcloud auth application-default login          # or a service account through ADC

# 1. Read prices and SKUs, show the plan. Writes nothing to AIPlex.
aiplex usage prices sync --billing-account 012345-6789AB-CDEF01 --mapping prices-mapping.yaml

# 2. Let a model propose entries for SKUs the file does not name yet.
aiplex usage prices sync --billing-account 012345-6789AB-CDEF01 --mapping prices-mapping.yaml \
  --draft-with team/<model>

# 3. Review the file, change the right entries to status: accepted (or name them with --accept),
#    check the plan again, then write.
aiplex usage prices sync --billing-account 012345-6789AB-CDEF01 --mapping prices-mapping.yaml --apply
```

| Flag | Meaning |
| --- | --- |
| `--billing-account` | Required. The billing account id, `XXXXXX-XXXXXX-XXXXXX` (a `billingAccounts/` prefix is accepted). |
| `--service` | The Google billing service id whose SKUs are read. Default `C7E2-9256-1C43`, the id Google's SKU catalogue uses for Vertex AI. The id is checked against the `XXXX-XXXX-XXXX` form before it goes into the API filter. |
| `--mapping` | The mapping file. Default `prices-mapping.yaml`. It is created when missing and is written only when drafting adds entries or `--accept` changes one. |
| `--draft-with <access-point>/<model>` | Draft entries for unmapped SKUs (see [drafting](#drafting-with-a-model)). |
| `--accept <sku_id>` | Mark that SKU's `proposed` entry `accepted`, in the file and for this run. Repeatable. A SKU with no proposed entry is an error. |
| `--apply` | Write the planned prices to AIPlex. Without it the command prints the plan and writes nothing to AIPlex. |
| `--replace` | Also replace an existing price with the same id that this sync did not write. |
| `--yes`, `-y` | Do not ask before writing. Required when there is no terminal. |
| `--quota-project` | Google project the API calls are billed to (sent as `x-goog-user-project`). Defaults to the quota project of the credentials. |

`-o json` prints the plan (and with `--apply` the results) as JSON.

### Google credentials

The command uses Application Default Credentials with the
`https://www.googleapis.com/auth/cloud-billing.readonly` scope. The identity needs to be
able to read the billing account's SKUs and prices (a billing account viewer role on the
account is the usual grant). The token is held by the OAuth2 token source only: it is never
printed, logged, written to the mapping file or sent to AIPlex.

The calls made are:

- `GET https://cloudbilling.googleapis.com/v1beta/billingAccounts/{id}/skus?filter=service="services/{service}"`,
  paginated, for the SKU ids and their text.
- `GET https://cloudbilling.googleapis.com/v1beta/billingAccounts/{id}/skus/-/prices`, paginated, for
  every price of the account. Only prices of SKUs of the chosen service are used.

## The mapping file

```yaml
version: 1
entries:
  - sku_id: 1A2B-3C4D-5E6F
    sku_description: <model> Input Text Tokens
    model: <model>
    provider: google
    meter: input_tokens
    status: accepted
    note: reviewed 2026-12-29
  - sku_id: 7A8B-9C0D-1E2F
    sku_description: <model> Batch Output Text Tokens
    model: <model>
    provider: google
    meter: output_tokens
    batch: true
    status: proposed
    note: 'drafted by team/<model>, confidence 0.91: batch output text tokens'
  - sku_id: 3A4B-5C6D-7E8F
    status: ignored
    note: context cache storage, priced per hour
```

| Field | Meaning |
| --- | --- |
| `sku_id` | The Google SKU id. One entry per SKU; a SKU named twice is invalid and stays unpriced. |
| `sku_description` | The SKU text when the entry was reviewed. If Google's text for the SKU changes, an accepted entry with a different `sku_description` is not applied until someone reviews it again and updates the field. Leave it empty to skip this check. |
| `model` | The `model_id` the price matches on usage records (what callers send). |
| `provider` | The provider id usage records carry, one of the providers the [price catalogue](usage-ledger.md#price-catalogue) maps to (`google` for Gemini on Vertex AI). |
| `meter` | One of `input_tokens`, `output_tokens`, `cache_read_tokens`, `cache_write_tokens`, `input_audio_tokens`, `input_image_tokens`, `input_video_tokens`, `output_audio_tokens`, `output_image_tokens`. `reasoning_tokens` and `requests` are not accepted. |
| `batch` | `true` for a SKU that prices batch requests only. Its entries make a separate price that matches batch exchanges only. |
| `status` | `accepted` (applied), `proposed` (drafted, never applied) or `ignored` (reviewed, deliberately not priced). |
| `note` | Free text. |

Unknown fields and other statuses are refused when the file is read, so a typo does not
silently drop an entry.

## Checks before anything is written

Every accepted entry, and every model it contributes to, is checked. Whatever fails is
listed under "Left unpriced" with the reason; nothing is guessed and no zero is written for
something unknown.

- **SKU still exists.** An accepted entry whose SKU the API did not return is a warning.
- **Unit.** The price must be per token. A unit of `token` is accepted; a generic `count`
  unit only when the SKU text says tokens. A price per character is refused: the ledger
  counts tokens, and characters do not convert to tokens exactly. Per-hour, per-byte and
  every other unit is refused.
- **Exact conversion.** The unit quantity must be a positive whole number (Google states, for
  example, a price per 1,000,000 tokens). The amount (`units` plus `nanos`) divided by the
  quantity is converted with exact rational arithmetic to the ledger's numerator and
  denominator at scale 6. A value that does not fit is refused, never rounded.
- **One tier.** A price with more than one usage tier, or whose only tier does not start at 0,
  is refused.
- **Contract or list.** The tier's contract price is used when the API states one, the list
  price otherwise; the plan shows which.
- **Currency.** The tier's currency must match the price's, and a model's SKUs must share one
  currency.
- **One SKU per meter.** If two accepted SKUs map to the same model, provider, batch flag
  and meter (context-length tiers and regional SKUs look like this), the whole model is left
  unpriced. Mark all but one of them `ignored` if that is what you mean.
- **Complete models only.** A model is priced only when both `input_tokens` and
  `output_tokens` are. Otherwise none of its meters are written.
- **Cross-check.** Each rate is compared with the bundled [price catalogue](usage-ledger.md#price-catalogue)
  (litellm) list price for the same provider and model. A difference of more than 50% is a
  warning, not a refusal: contract prices can be lower. Non-USD prices and models the
  catalogue does not list are not cross-checked, and the plan says so.

## What is written

One price per model (and one more per model with batch SKUs), with the id
`gcp-<provider>-<model>` (`-batch` appended for batch), every character outside `[a-z0-9._-]`
replaced by a dash, and provenance in its `source`:

| `source` field | Value |
| --- | --- |
| `catalog` | `google-pricing-api` |
| `commit` | `skus:` and the SKU ids the rates came from |
| `retrieved_at` | When the prices were read |
| `source_url` | The billing account's SKU collection URL |

A later sync replaces a price it wrote before (it recognises its own `source.catalog`),
unless discounts, tiers or an effective window were added to it since, and leaves an
identical price alone. It never replaces a price with the same id from anywhere
else without `--replace`, and never adds a price beside another price that already covers
the same provider, model and batch selector, because two equally specific prices tie and a
tie makes cost unknown. As with every price, saving one does not recalculate existing
records; see [back-estimation](usage-ledger.md#back-estimation).

## Drafting with a model

`--draft-with <access-point>/<model>` sends the SKUs the mapping file does not name to a model
through your access point's OpenAI-compatible endpoint
(`POST {AIPlex URL}/ap/{access-point}/v1/chat/completions`), with your normal AIPlex token,
40 SKUs per request. It is an ordinary model call: the access point's limits apply and it is
recorded in the usage ledger.

- **What is sent.** Only the SKU id, the SKU text, its unit and the service id: public
  catalogue text. The billing account id, prices, the mapping file and Google credentials are
  not sent.
- **What is kept.** The answer must be one JSON object. An answer that does not parse yields
  no drafts. Each proposal is dropped if it names a SKU that was not asked about, a SKU twice,
  a model id that is not a plain identifier, a provider or meter outside the allowed lists, or
  a confidence outside 0 to 1. The reason is stored with control characters removed.
- **What happens to drafts.** They are added to the mapping file as `status: proposed`, with
  the SKU text and a note naming the access point, model, confidence and reason. They are
  never applied until a person changes them to `accepted` or passes `--accept`. The model
  does not set `batch`; set it yourself on batch SKUs.
- A drafting request that fails is reported and its SKUs stay unmapped; the rest of the sync
  goes on.

Drafting removes typing, not review. The checks above catch a wrong unit, a duplicate or a
missing meter; they cannot tell that a SKU for one model was proposed for another.

## Limits

- **Not validated against a live billing account.** The client is built from Google's
  published REST reference for the `v1beta` Pricing API and tested against a fake server with
  the same shapes. The API is a beta: field names and behaviour can change.
- **SKU text can change.** Google's SKU descriptions are not a stable contract. Keep
  `sku_description` in accepted entries so a change stops the entry instead of silently
  mispricing.
- **Drafts are proposals only**, and their quality depends on the model you choose.
- **Not expressible:** tiered prices, context-length tiers (an AIPlex price can hold them,
  but the sync does not build them from separate SKUs), character prices, and non-token
  units. They stay unpriced.
- **Prices only, not discounts.** A contract price is written as the rate. Effective-dated
  [contract discounts](usage-ledger.md#contract-discounts--dual-grossnet-costs) are not created.
- **Budgets.** Cost budgets are priced by QuotaPlex price books, not by these prices (see
  [budgets](budgets.md#cost-and-unknown-prices)). A synced price reaches a budget only if a
  price book is built from it with `aiplex quota deployment-file`, where a separate change adds
  that; this command does not touch quota policy.
