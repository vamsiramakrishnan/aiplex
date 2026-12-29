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

## From the API and Console

The same sync runs on the API server for administrators, so it can be driven from the
[Console](#in-the-console), the Go SDK, the read-only MCP tools of `aiplex mcp serve` or any HTTP
client without Google credentials on the admin's machine. The server reads
Google with **its own Google identity**: Application Default Credentials, which on Google Cloud
is workload identity or the attached service account. No key is configured in AIPlex.

Settings, on every replica (the API reads them at startup):

| Setting | Meaning |
| --- | --- |
| `AIPLEX_BILLING_ACCOUNT` | Required for the price and mapping routes, and the only setting they need. The billing account id; a `billingAccounts/` prefix and lower case are accepted and normalized. An invalid value stops the server at startup. |
| `AIPLEX_BILLING_SERVICE` | The billing service id whose SKUs are read. Default `C7E2-9256-1C43` (Vertex AI). |
| `AIPLEX_BILLING_EXPORT_TABLE`, `AIPLEX_BILLING_JOB_PROJECT` | For [reconciliation](usage-ledger.md#from-the-api-and-console) only; price sync does not need them. |

The server's identity needs read access to the billing account's SKUs and prices (for example
the Billing Account Viewer role, which includes `billing.billingAccounts.get`).

Routes (all under `/api/v1`, JSON, admin role only). They are deployment-wide: an identity bound to
another tenant is refused. The mapping and the prices they write belong to the caller's tenant, which
comes from the verified identity only.

| Route | What it does |
| --- | --- |
| `GET /billing/config` | `configured` (true only when both `AIPLEX_BILLING_ACCOUNT` and `AIPLEX_BILLING_EXPORT_TABLE` are set; each route needs only its own), `billing_account`, `export_table`, `service`, `identity` (`workload`: credentials from the metadata server; `adc`: a credentials file; `unavailable`: none found) and `missing` (the settings that are not set). It looks for credentials but does not request a token, so `workload` or `adc` does not prove that Google will accept them. |
| `GET /billing/price-mapping` | `{"mapping": {...}, "revision": n, "digest": "sha256:..."}`. The mapping is the same document as the mapping file, as JSON. None saved is an empty mapping at revision 0. |
| `PUT /billing/price-mapping` | Body `{"mapping": {...}, "expected_digest": "sha256:..."}`. `expected_digest` is the digest the edit started from (`""` or the empty mapping's digest when none is saved); any other digest is refused with 409 `PRICE_MAPPING_CONFLICT`, so two admins cannot overwrite each other. Answers like `GET`. |
| `POST /billing/price-mapping/draft` | Body `{"access_point": "<id>", "model": "<model>"}`. Drafts entries for the SKUs the stored mapping does not name and answers `{"proposed": [entries with status proposed], "warnings": [...]}`. **Nothing is stored**: the Console shows the drafts, and the admin saves the ones they accept with `PUT` (as `accepted`, or `rejected` to remember the decision). |
| `POST /billing/prices/plan` | Body empty, `{}` or `{"replace": true\|false}`. Reads the account's SKUs and prices, applies the accepted entries with every check above, and answers the plan. **Writes nothing.** |
| `POST /billing/prices/apply` | Body `{"plan_digest": "sha256:...", "models": ["<model>", ...], "replace": false}`, 1 to 200 models. `replace` must be the value the plan was made with: apply builds the plan again with it, and if the digest is not the one reviewed (a changed input, or another `replace`) it is refused with 409 `PRICE_PLAN_STALE`. Otherwise it writes the listed models' prices only. |

The plan lists `prices`, each with `model`, `surface` (always `""`: synced prices are not
surface-scoped), `price_id`, `status`, `current` (the saved price, or `null`), `proposed` (the
model-price that would be written), `skus` and, when a price is kept, `detail`:

| `status` | Meaning |
| --- | --- |
| `new` | No price has this id, and none covers the model. Apply creates it. |
| `changed` | A price this sync wrote before has other rates, or `replace` is set. Apply replaces it at the revision the plan saw. |
| `unchanged` | The saved price is identical. Apply writes nothing and lists the model under `unchanged`. |
| `kept_manual` | A price with this id did not come from a sync (or was edited after it), or another price already covers the same provider, model and batch selector. Apply refuses it. Plan with `replace` to overwrite a price with the same id; a price under another id must be deleted first. |

`unpriced` lists models the plan cannot price (`status` `incomplete`, `conflict` or `invalid`, with
the reason) and `skipped` the SKUs it does not use (`unmapped`, `proposed`, `ignored`, `rejected`,
`invalid`). `plan_digest` is the SHA-256 of the planned prices (without the time they were read),
their statuses, the revisions of the saved prices they replace, and `replace`. A changed account
price, mapping, or saved price therefore makes a reviewed plan stale. Apply answers
`{"applied": [{"model", "price_id", "revision"}], "unchanged": ["<model>", ...], "refused": [{"model", "price_id", "reason"}]}`
(`price_id` is left out of a refusal for a model that is not in the plan).
A model that is not in the plan, a `kept_manual` price, and a price that changed while it was being
written are refused, each with its reason; the others are still written.

Stored mapping. The mapping is a tenant resource of kind `price-mapping` with id `default`, stored
in sorted order. A `PUT` is checked more strictly than a file: besides the file's checks, a SKU may
appear once, `sku_description` is at most 300 and `note` at most 400 characters without control
characters, a `model`, `provider` or `meter` that is set must be usable, and an `accepted` entry
must have all three. Unknown fields are refused, and an omitted `version` means `1`. The stored
document is at most 1 MiB. A saved mapping that no longer validates answers 503
`PRICE_MAPPING_UNAVAILABLE`; it is never treated as empty, and a `PUT` replaces it.

Drafting from the API. The server sends the drafting request to the access point's
`/v1/chat/completions` route **in process**, through the same router that serves every call, with
the admin's own credential headers (`Authorization`, an IAP assertion) from the billing request.
The access point therefore admits the admin or refuses them, and its policies, limits and the usage
ledger apply as to any call; the credential never leaves the server. As on the CLI, only SKU ids,
their text, their unit and the service id are sent, 40 per model call and at most 200 per drafting
request (the first 200 unmapped SKUs by id; `warnings` says how many were left for the next
request, which sees the entries saved since). A batch the access point refuses is reported in
`warnings`. A caller identified only by a TLS client certificate is forwarded with the same
connection state, which has not been tested.

Errors use the API's flat envelope, `{"code": "...", "message": "..."}` (with `request_id` and
`trace_id` when known); the Go SDK returns it as an `*aiplex.Error` with `Code` and `StatusCode`.

| Status and code | When |
| --- | --- |
| 503 `BILLING_NOT_CONFIGURED` | The setting a route needs is not set (the message names every missing setting; `GET /billing/config` always answers), or the server has no Google identity. The setup check `BILLING_NOT_CONFIGURED` (info) reports the missing settings. |
| 403 `BILLING_PERMISSION_DENIED` | Google refused the server's identity; the message names the permission. |
| 502 `UPSTREAM_UNAVAILABLE` | Google did not answer, or answered with another error. |
| 409 `PRICE_MAPPING_CONFLICT`, `PRICE_PLAN_STALE` | See above. |
| 503 `PRICE_MAPPING_UNAVAILABLE` | The saved mapping no longer validates; a `PUT` replaces it. |
| 503 `RESOURCES_UNAVAILABLE` | The resource store could not be read or written. |
| 503 `DRAFTING_UNAVAILABLE` | This server cannot serve drafting calls in process. |
| 400 `INVALID_PRICE_MAPPING`, `BAD_REQUEST` | The body is not valid. |
| 403 `FORBIDDEN`, `TENANT_REQUIRED` | The caller is not an admin, or has no verified tenant. |

The Go SDK has `GetBillingConfig`, `GetPriceMapping`, `PutPriceMapping`, `DraftPriceMapping`,
`PlanBillingPrices`, `ApplyBillingPrices` and `ReconcileBilling`. `aiplex mcp serve` has the
read-only tools `billing_config` and `price_sync_plan`: they report the settings and the plan and
never apply it (see [harness onboarding](harness-onboarding.md)). Saving the mapping and applying
a plan are left to the Console, the SDK or HTTP.

Limits of the API path, besides those below: plan and apply each read the Pricing API again (apply
must, to check the digest), so a large account takes two full reads. A mapping file kept for the
CLI and the stored mapping are separate; to move one to the other, send the file's entries as JSON
with `PUT`. The routes are tested against loopback fakes of the Pricing API and BigQuery only, in
`internal/api` and end to end through the real binary (`tests/e2e`).

### In the Console

Administrators can run the same flow on the prices page (Usage, Model prices, **Sync from
Google Cloud**). Other roles see the button disabled with the reason. The Console calls the
API's billing routes, and the API calls Google with its own identity (workload identity or
Application Default Credentials). No Google key or token passes through the browser.

1. **Billing settings.** `GET /api/v1/billing/config` says whether the server has the billing
   account and service, which identity it uses and which settings are missing. Price sync needs
   only `AIPLEX_BILLING_ACCOUNT`: when it is not set, the page names the missing settings and
   offers nothing else; a missing export table is shown as needed only for reconciliation.
2. **Check prices.** `POST /api/v1/billing/prices/plan` returns the plan, which writes nothing.
   Each row shows the model, the price id, its status (`new`, `changed`, `unchanged`,
   `kept manual`, with the server's reason for a kept row) and the current and proposed rates.
   The unpriced models and the skipped SKUs, each with its status and reason, and the warnings are
   listed below it. **Replace prices set by hand** sends `replace: true`.
3. **Apply selected.** Only `new` and `changed` rows can be selected.
   `POST /api/v1/billing/prices/apply` sends the plan digest, the selected models and the
   `replace` the plan was made with (if the checkbox changed after the check, the page says so and
   applies the plan as checked). If the prices, the mapping or the saved prices changed after the
   check, the server answers 409 `PRICE_PLAN_STALE`. Then nothing is written and the page asks you
   to check prices again. The result names each written price id and revision, the models that
   already matched and each refusal with its reason.
4. **SKU mapping.** The mapping is stored per tenant on the server
   (`GET`/`PUT /api/v1/billing/price-mapping`). The page lists each entry with its status.
   **Draft with a model** takes an access point and one of its models and calls
   `POST /api/v1/billing/price-mapping/draft`, which stores nothing. You accept or reject
   each proposal. **Save decisions** saves the accepted ones with `status: accepted` and the
   rejected ones with `status: rejected`, against the digest the mapping was read at. A rejected
   entry is never priced, and because the mapping now names its SKU it is not drafted again. An
   entry you did not decide on is not saved. If someone saved the mapping in the meantime, the
   server answers 409 `PRICE_MAPPING_CONFLICT`. Then nothing is saved, your decisions are kept,
   and **Reload latest version** loads the new mapping to save against.

The Console screens are tested with mocked responses in the shape the server writes (including
its flat error envelope). They have not been run against a live billing account.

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
| `status` | `accepted` (applied), `proposed` (drafted, never applied), `ignored` (reviewed, deliberately not priced) or `rejected` (a drafted entry the reviewer turned down; treated like `ignored`). |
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
