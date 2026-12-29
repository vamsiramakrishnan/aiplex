# Budgets

A budget caps cost, tokens or requests for a team, project, access point or other set of callers over a calendar window. Budgets sit above [QuotaPlex](quotaplex-core.md) per-caller controls and form a tree: a request draws from its own budget and from every parent, and is refused when any one of them is exhausted.

Budgets are not a second limiter. A budget is a saved tenant resource (`kind: budget`). When a managed model or tool request is admitted, the quota host works out which budgets the request draws from and passes them to QuotaPlex in the request's demand. QuotaPlex checks them in the same transaction as the operator policy's own budgets, rates and concurrency limits, so there is one admission decision, one reservation and one settlement.

Admission, preview and replay use the same counter key. For a per-principal model budget, aliases of one verified provider model share a counter. Missing identity or model information prevents constructing that key.

## Requirements

QuotaPlex must be on for the tenant (`AIPLEX_MODULES` includes `quotaplex` and `AIPLEX_QUOTA_FILE` names an operator policy file; see [managed QuotaPlex execution](quotaplex-integration.md); `aiplex quota deployment-file` [writes that file](quotaplex-integration.md#generate-the-file-from-what-is-saved) from the saved surfaces and connections). Saving a budget without QuotaPlex is refused with `409 QUOTAPLEX_REQUIRED`: a budget that cannot be enforced must not look active. Locally, `aiplex dev --quota` turns QuotaPlex on for the mock surfaces and tools ([below](#local-development)).

Every managed operation still needs its QuotaPlex binding; budgets do not add coverage. An operation without a binding is refused as before.

## Specification

```json
{
  "id": "platform",
  "display_name": "Platform team",
  "parent": "engineering",
  "limit": {"unit": "cost", "currency": "USD", "amount": "250.00"},
  "window": {"kind": "calendar", "unit": "month", "time_zone": "Australia/Melbourne"},
  "members": {
    "groups": [{"source": "source-3f9c...", "id": "platform-eng"}],
    "principals": [],
    "agents": [],
    "client_registrations": [],
    "access_points": ["ide"],
    "projects": ["apollo"]
  },
  "on_unknown_cost": "deny",
  "include_tool_calls": false,
  "thresholds": [50, 80, 100]
}
```

| Field | Rules |
| --- | --- |
| `id` | `[A-Za-z0-9._-]`, 1 to 64 characters, equal to the resource id. |
| `display_name` | Optional text on one line, up to 128 characters in any script (Unicode code points). Shown in refusals to members. |
| `parent` | Optional id of another budget. The tree has at most 4 levels, no cycles, and at most 128 budgets per tenant. A parent must exist when the child is saved; a parent with children cannot be deleted. Partitioned budgets cannot be parents. |
| `limit.unit` | `cost`, `tokens` or `requests` (set on `limit` for a single-window budget, or per entry in `windows[]`; all windows of a budget share one unit and, for `cost`, one currency). |
| `limit.currency` | Required for `cost` (three upper-case letters), refused otherwise. |
| `limit.amount` | An exact non-negative decimal **string**. Whole numbers for `tokens` and `requests`. For `cost`, no more decimal places than the scale of the policy's money meter; an amount that is finer is refused, never rounded. |
| `window` / `windows[]` | Either one `limit` + `window`, or `windows[]` of 1 to 8 `{id, limit, window}` entries enforced atomically together (for example a `5h` rolling window, a custom-anchored `tumbling` window, and a `month` calendar window). `tumbling` windows accept optional `window.anchor` (RFC 3339 UTC ending in `Z`). See [windows](#windows). |
| `partition` | `shared` (default, one counter for all matching members), `per_principal` (one per verified caller), `per_actor` (one per delegated or workload actor), `per_principal_model` (one per verified caller and provider-qualified canonical model), or `per_principal_project` (one per verified caller and configured access point project). |
| `override_group`, `precedence` | Optional override group (`[A-Za-z0-9._-]`, up to 64 characters) and integer `precedence`, for partitioned budgets only. When multiple matching budgets share an `override_group`, only the highest `precedence` budget (and its ancestors) draws, and an equal-precedence tie fails closed with `409 QUOTA_BUDGET_AMBIGUOUS`. Shared caps remain additive. |
| `counter_scope` | `budget` (default, each budget keeps its own counter and groups can have different window shapes) or `override_group` (requires a partitioned budget and a non-empty `override_group`). Sets QuotaPlex `CounterID` to `override-group:<group>` so spent, reserved, and threshold counters carry over when a caller moves between tier budgets in the same `override_group`. All `counter_scope: "override_group"` budgets in the same group must agree on `partition`, `unit`, `currency`, and single/multi-window shapes (including matching `tumbling` `window.anchor`) and window IDs. |
| `members` | See [members](#members). Empty members match nobody directly; such a budget draws only through its children. |
| `on_unknown_cost` | `cost` only. `deny` (default) or `allow_and_flag`. See [unknown cost](#cost-and-unknown-prices). |
| `metering_basis` | `cost` only, optional. `"net"` (default: meters post-discount spend when an active [contract discount](usage-ledger.md#contract-discounts--dual-grossnet-costs) applies) or `"gross"` (meters pre-discount list price; selects a distinct `DrawShape` counter). Refused on `tokens` and `requests` budgets (`400 INVALID_SPEC`). See [metering basis: net vs gross](#metering-basis-net-vs-gross). |
| `include_tool_calls` | `cost` only, optional, default `false`. When `true` the budget also counts managed tool calls at their price. Deployment actions are not counted by it: they are never charged or refused through this field, whatever the price book says. See [tool calls in a cost budget](#tool-calls-in-a-cost-budget). Refused on `requests` and `tokens` budgets. |
| `include_agent_calls` | `cost` or `tokens`, optional, default `false`. When `true` the budget also counts managed `a2aplex` agent invocations (including `google-gemini-enterprise`) per policy rules. Refused on `requests` (already counts agent calls). |
| `include_skill_calls` | `cost` or `tokens`, optional, default `false`. When `true` the budget also counts managed `skillsplex` skill calls. Refused on `requests` (already counts every plane). |
| `self_service_topup` | Optional, default `true`. `false` leaves the top-up link out of this budget's refusals and refuses [top-up requests](#self-service-mebudgets-and-receipted-top-up-requests) for it. See [what a refusal reveals](#what-a-refusal-reveals). Only `false` is stored. Releases before 2.2.0 refuse every call of a tenant that has a budget with this field: see [compatibility](compatibility.md#upgrade-from-210). |
| `refusal_message` | Optional text on one line, up to 512 characters in any script (Unicode code points). Callers read it when this budget is exhausted, those who reach it through a child budget included, so write it for all of them. `aiplex voice` and the receipt of `aiplex mcp task` do not show it. A Gemini Live session shows about the first 100 bytes, because a close frame has no room for more. Stored only when it is not empty. Releases before 2.2.0 treat it like `self_service_topup`. |
| `thresholds` | Up to 8 distinct percentages from 1 to 100. Default 50, 80, 100. See [thresholds](#thresholds-and-status). |

Unknown fields are refused. A cost budget's currency must equal the currency of every cost budget above it: budgets do not roll up across currencies. Saving also checks, when QuotaPlex runs, that the quota policy has a money meter in that currency (for cost) or a meter of that unit, and that the amount is exact at the meter's scale.

## Members

**Select who draws before filtering what they use.** For example, `--partition per_principal --group developers --model-prefix gemini-` gives each developer a separate counter for matching models. Omitting the group would match nobody. The API and CLI reject writes to partitioned budgets with target filters alone. Existing records still load. Check `aiplex budgets list` for zero members and repair a budget with `aiplex budgets update <id> --add group=developers` after verifying the intended group.

Shared budgets can draw through children without any direct members. An empty partitioned budget can be staged without filters, but it enforces nothing until you add members.

A request draws from a budget when at least one identity or entry-point selector matches (`groups`, `principals`, `agents`, `client_registrations`, `access_points`, or `projects`) **and**, when target filters are configured (`providers`, `surfaces`, `models`, or `model_prefixes`), those filters also match. Every selector is a verified fact or administrator-set configuration. None is read from a header, query or body.

| Selector | Matches | Applies to |
| --- | --- | --- |
| `groups` | A group in the caller's **verified** token groups or actor groups, source-qualified exactly as access point subjects are | every managed route |
| `principals` | The caller's canonical principal id | every managed route |
| `agents` | The delegated actor's id, or a workload principal acting as itself | every managed route |
| `client_registrations` | A ClientPlex registration id equal to the token's verified authorized party | requests through an access point |
| `access_points` | The access point the request entered through | requests through an access point |
| `projects` | The `project` label an administrator set on the access point | requests through an access point |
| `providers` | Optional filter narrowing matched draws to specific provider IDs (for example `google`, `anthropic`, `openai`, `bedrock`, `azure-openai`, `google-gemini-enterprise`) | every managed route |
| `surfaces` | Optional filter (up to `128` unique surface IDs matching `^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`) matching the verified `SurfaceID` of the target surface. Requests without a verified surface (no resolved access point or egress surface) never match a surface-scoped budget. | model, tool, and egress routes with a verified surface |
| `models` | Optional filter (up to `128` exact model IDs) narrowing matched draws to specific models | model requests |
| `model_prefixes` | Optional filter (up to `128` unique, case-sensitive prefixes, 1 to 128 printable non-whitespace ASCII bytes `0x21..0x7e`, **no** wildcards or regex metacharacters `* ? [ ] ( ) { } ^ $ \ | +`) | model requests |

When `providers` is set, it ANDs with `surfaces` (if set) and with model matching (if `models` or `model_prefixes` is set). When **both** `models` and `model_prefixes` are non-empty on the same budget, the request's verified model name must be non-empty and matches if it equals an entry in `models` **or** starts with a case-sensitive prefix in `model_prefixes` (for diagnostics, QuotaPlex logs the exact match or longest matching prefix as `model_prefix:<prefix>`). That lets a single track cover a model family (`gemini-`) plus specific exact IDs without wildcards. A [batch](model-batches.md#models-of-a-batch) on several models matches when one of them matches, and the budget then counts the whole batch.

Access points also carry `labels` (trusted tag keys stamped on usage records, see the usage ledger). A budget's `projects` selector deliberately matches the access point's `project` field only, not `labels`: `project` is a single, validated, dedicated field, so a tag key someone adds for reporting cannot silently move spend between budgets. Tags that callers may send in an allowlisted header never select a budget.

A free-form project label is trusted only because only an administrator can set it, on the access point specification (`"project": "apollo"`). A request header such as `X-Project` never selects a budget (there is a test for this).

A request also draws from **every applicable ancestor** of each budget it matches: if `platform` has parent `engineering`, a platform request draws from both, and `engineering` may have no members of its own. Ancestors must opt in to the call's plane where required, such as `include_tool_calls` for tool cost. A caller who belongs to two unrelated budgets draws from both and their ancestors; a shared ancestor is drawn once. A request may draw from at most 256 budget window counters; beyond that it is refused (`QUOTA_BUDGET_TOO_MANY`). These draws commit together with the operator policy's budget, rate and concurrency controls, within the [core transaction bounds](quotaplex-core.md#storage-and-module-lifecycle).

### Compound partitions

`per_principal_model` counts model calls and uses the provider and canonical model resolved by the managed surface. Two aliases for the same provider and model share the caller's counter. Model IDs from different providers have separate counters. On egress, this requires a model matched to a saved access point route and a valid saved surface. In this mode, `members.providers`, `members.models`, and `members.model_prefixes` use the resolved provider and model. A missing provider or model cannot rule out a budget whose filter would require that dimension.

`per_principal_project` uses the saved access point's `project` field. Two access points with the same project share the caller's counter, and each project has its own counter. A call that matches a compound budget but lacks a required dimension is refused with `403 QUOTA_BUDGET_PARTITION_REQUIRED`. Under `per_principal_model` these are a batch on several models and every operation that names no model, such as the upload of an input file. Use access point membership selectors when a project budget should apply only to specific routes.

```sh
aiplex budgets create model-allowance --unit requests --amount 100 --window day \
  --access-point ide --partition per_principal_model
```

### Unknown group membership

If the identity source did not verify the caller's groups (the group claim is missing, malformed or an overage), **the request is refused** with `503 QUOTA_MEMBERSHIP_UNAVAILABLE`, whether or not the caller would have matched a group budget. This is not new behaviour: QuotaPlex has always refused a managed request whose principal membership cannot be established. Budgets inherit it for a reason. Access point admission and role bindings treat unknown groups as "no match", which is safe there because a non-match withholds a privilege. A budget is a restriction, so treating unknown as "not a member" would let a caller escape a limit. A caller whose group list is verified and empty is a non-member of every group budget and is unaffected by them.

Reads follow the same rule: a caller with unknown groups is not a member for the purposes of `status`, and gets the same `404` as a non-member.

## Units

| Unit | What is counted | Which requests |
| --- | --- | --- |
| `requests` | The binding's request meters (meters of unit `requests`) | every plane |
| `tokens` | The **sum** of the binding's mapped token meters (uncached input, cached, output, thought and so on) | model requests only |
| `cost` | The sum of the money meters in the budget's currency, priced by the policy's price book | model requests; also tool calls when `include_tool_calls` is `true`, and priced `a2aplex` agent invocations when `include_agent_calls` is `true` |

Token budgets do not count tool or agent calls. Cost budgets count tool calls only when they opt in with `include_tool_calls`, and count agent calls only when they opt in with `include_agent_calls`. A model request on a binding that maps no token meter (a `request-count` binding) cannot be metered in tokens: it is refused with `403 QUOTA_BUDGET_UNSUPPORTED_OPERATION` rather than counted as zero.

Token meters are disjoint, so their sum is not a provider's "total tokens" figure. It includes cache reads and writes if the binding maps them. The reservation at admission is the sum of each meter's trusted exposure bound; each input subset reserves the whole attested input ceiling, so a token or cost budget can reserve several times what a request finally uses. See [model metering profiles](model-metering-profiles.md).

### Cost and unknown prices

A cost budget counts money meters. Money comes only from QuotaPlex price books in the operator policy: versioned, exact rational prices per raw meter. Budgets do not read the usage ledger's price resources at admission. `aiplex quota deployment-file` renders price books from the saved `model-price` records for the bindings it can price exactly and lists the rest as unpriced ([price books from saved prices](quotaplex-integration.md#price-books-from-saved-prices)); books written by hand are still possible. Prices written by [price sync](price-sync.md) from a Google Cloud billing account reach budgets the same way.

A request whose cost cannot be computed is never counted as zero. A request is uncostable when no price book matches its target, or the matching book does not price every billable meter the request bounds.

| `on_unknown_cost` | Behaviour |
| --- | --- |
| `deny` (default) | The request is refused: `403 QUOTA_BUDGET_COST_UNKNOWN`, naming the budget to its members. |
| `allow_and_flag` | The request is admitted, draws nothing from that budget, and increments the budget's `unknown_cost_requests` counter, shown by `status`. It still draws from every other budget. |

`allow_and_flag` means the budget does not see that spend. Treat `unknown_cost_requests` as spend the budget cannot bound. This exception covers missing prices only. If a known price produces an amount outside the signed 64-bit range, QuotaPlex refuses admission with `quantity_overflow`. If actual usage overflows at settlement, the reservation remains held for reconciliation.

If the quota policy has a price book that matches a target but does not price all of its billable meters, QuotaPlex itself refuses the request (`unpriced_meter`) even without a cost budget, unless every cost budget that applies is `allow_and_flag`. That is the existing QuotaPlex rule.

### Metering basis: net vs gross

A `cost` budget accepts `"metering_basis": "net"` (default) or `"gross"` (`--metering-basis` on `aiplex budgets create` or `update`). `"tokens"` and `"requests"` budgets reject `metering_basis` (`400 INVALID_SPEC`).

* **`"net"` (default):** Draws post-discount USD spend when an active [contract discount](usage-ledger.md#contract-discounts--dual-grossnet-costs) applies to the serving provider/surface/model, matching `net_cost_usd` in the usage ledger. Empty and `"net"` canonicalize to the same `DrawShape`, so existing budgets keep their counters.
* **`"gross"`:** Draws pre-discount list prices from QuotaPlex `price_books` (`grossMoney`), allowing finance teams to enforce list-price caps independently of negotiated supplier discounts. `"gross"` selects a distinct `DrawShape` counter from `"net"`.
* **Fail-closed unpriced & ambiguous rules:** Regardless of `metering_basis`, a request with no complete price fails closed (`403 QUOTA_BUDGET_COST_UNKNOWN`) unless `on_unknown_cost` is `"allow_and_flag"`, and competing contract discounts that tie in specificity/priority with differing percentages fail closed (`409 QUOTA_DISCOUNT_AMBIGUOUS`) before upstream dispatch.

### Tool calls in a cost budget

A cost budget counts model calls only, unless its specification sets `"include_tool_calls": true` (`--include-tool-calls` on `aiplex budgets create` or `update`). This is opt-in and off by default: a budget saved before the field existed, or saved without it, is not charged for tool calls and never refuses one, whether or not the tool is priced. Turning the field on or off keeps the budget's counter; it is not part of the counter's shape.

With the field set, a managed tool call (the `mcplex` plane, through an access point or `/api/v1/mcp/connections/{id}/invoke`) by a member draws from the budget exactly as a model call does:

* **Price.** The quota policy prices the tool call’s billable binding meters in the budget’s currency. A request-count binding can price each call. A [tool-usage binding](quotaplex-integration.md#tool-response-size-and-duration-tool-usage) can also price response bytes and elapsed milliseconds. A price book matches a tool call by `plane: mcplex`, the connection id as `resource_id`, or `operation` `tools/call:<tool>`. The usage ledger's price resources are not used.
* **Admission.** The priced call is reserved against the budget, in the same transaction as every other control, before the tool server is contacted. If the budget cannot cover it the call is refused (`QUOTA_BUDGET_EXHAUSTED`, HTTP 429 with `Retry-After`) and the tool server sees no request.
* **No price.** A tool call with no matching price is refused with `QUOTA_BUDGET_COST_UNKNOWN` (`budget "…" is a cost budget and this tool call has no price`), before dispatch, under the default `on_unknown_cost: deny`. Under `allow_and_flag` it is admitted and counted in `unknown_cost_requests`, as for a model.
* **Settlement.** A completed call settles at its priced usage. A call whose outcome is unknown (a truncated response, a stream without a final message, a timeout or a connection reset after the request was sent, a client disconnect) keeps its reservation as held exposure, which counts against the budget until recovery or reconciliation. If you let such calls [end by age](quotaplex-integration.md#calls-without-a-final-usage-report), a tool call counts as one call; its response bytes and time count only if they were observed.
* **Mixed spend.** Model and tool calls draw from the same counter, so `spent`, `reserved` and `remaining` in `status` include both.

Both tool routes return the budget refusal code in `X-Aiplex-Error-Code`, set `X-Should-Retry: false` and include `Retry-After` when a delay is known. The connection’s invoke route returns the HTTP status and a plain-text message. The access point returns HTTP 200 with a JSON-RPC error for the original request ID. For exhaustion, clients see `error.code = -32003`, `error.data.http_status = 429`, `error.data.reason = "quota_budget_exhausted"` and `error.data.automatic_retry = false`. Direct members can also read `budget_id`, `remaining` and `reservation` in `error.data` when available.

Deployment actions run on the `mcplex` plane too (operation `tools/call:anvil.<phase>:…`), but they are not tool calls for this field. The deployment path marks its admissions as deployment actions, and a cost budget never draws from one or refuses one, whatever the price book says, even when the same member's tool calls have exhausted it. A `requests` budget still counts deployment actions, as it counts every call.

A priced call and an unpriced call admitted under `allow_and_flag` share the budget's one counter: the priced call's cost is held and consumed, and the unpriced call is counted in `unknown_cost_requests`, never as zero spend, in either order. (Before this was fixed, the second kind of call in a window was refused with `409 QUOTA_ATTEMPT_CONFLICT`; this affected a priced and an unpriced model sharing such a budget too.) Counter records written before the fix still load and keep their counts: one first written by an unpriced call (no meter identity) adopts the budget's money meter on its next use, and one first written by a priced call already carries it.

## Windows

| `window.kind` | Fields | Meaning |
| --- | --- | --- |
| `calendar` | `unit`: `hour`, `day`, `week` or `month`; `time_zone`: an IANA zone (required); optional `reset_hour` (`0` to `23` for `day`, `week`, `month`), `weekday` (`monday`..`sunday` for `week`), `day_of_month` (`1` to `28` for `month`) | Resets at the configured local boundary in `time_zone` (top of every hour for `hour`; `reset_hour` — default `0` — every day, on `weekday` — default `monday` — or on `day_of_month` — default `1`). |
| `tumbling` | `hours`: `1` to `744`, or `minutes`: `1` to `44640`; optional `anchor` (RFC 3339 UTC timestamp string) | Consecutive fixed windows of that duration aligned to `anchor`, or to `2024-01-01T00:00:00Z` when omitted. `anchor` accepts at most 64 bytes with no whitespace, must end in uppercase `Z`, and requires year `0001..9999`. Supplying `anchor` on `calendar` or `rolling` fails closed with `400 INVALID_SPEC` (`window/anchor` or `windows/<i>/window/anchor`). |
| `rolling` | `hours`: `1` to `744`, or `minutes`: `1` to `44640` | Aligned rolling window enforced across up to 32 whole-second sub-buckets (for example 30 ten-minute sub-buckets for a `5h` window). Admission accounts for consumption in the active buckets, retained reservations and `rolling_debt`, and returns `Retry-After` until the earliest bucket expiry that restores enough capacity (when multiple budgets or windows are exhausted, `Retry-After` reflects the longest wait). |

Rolling windows are discretized, not exact trailing windows over individual event timestamps. Settled consumption expires at bucket boundaries, up to one bucket earlier than its exact trailing duration. Active holds and unknown exposure are retained independently of bucket expiry.

A calendar window is refused when the configured local reset instant does not exist or is ambiguous on any boundary date checked across `2024..2027` — including `unit: "hour"` in DST-observing zones (use `UTC`, a non-DST IANA zone such as `Asia/Tokyo`, `Asia/Singapore`, or `Asia/Kolkata`, or a 1-hour `tumbling` / `rolling` window instead); QuotaPlex does not guess an offset. Windows are half-open: a request is counted in the window (or rolling sub-bucket) in which it was admitted and settles there even if it finishes after the boundary.

Editing a budget's amount, name, parent, members or thresholds keeps its counter. Editing its unit, currency, partition or window (including `window.anchor`), or changing a `windows[].id`, selects a new counter without transferring existing consumption or holds. Existing attempts still settle against their original counters; reparenting does not retroactively charge a new ancestor. Treat structural edits as allocation migrations, not as usage-preserving changes within an active period. This differs from an operator-policy rule, whose structural lineage guard rejects such changes under the same rule identity.

## Reservation, settlement and the overshoot bound

Tokens and cost are only known after the response, so budgets use QuotaPlex's reserve-then-settle lifecycle. Where this admission sits among the other checks is in [request lifecycle](request-lifecycle.md#models).

1. **Admission** reserves the request's trusted exposure bound against every budget it draws from. A request is admitted only if `limit - consumed - reserved` is at least the reservation, for every budget, in one transaction. The bound is the request count for `requests`, the attested token bounds for `tokens` (the requested output cap plus the provider limits an operator attested) and the same bounds priced for `cost`.
2. **Settlement** replaces the reservation with the observed usage from the terminal upstream response. Unused reservation is released.
3. A request refused or aborted **before dispatch** (hook denial, missing grant, a failed dispatch-time recheck) releases its reservation and draws nothing.

**The bound.** Because every admission is atomic and checks reserved plus consumed against the limit, N concurrent requests cannot admit more than the limit allows. A concurrency test admits 40 parallel requests against a limit of 7 and gets exactly 7. A budget can end above its limit in one way only: a settled overrun, where the provider reports more usage than the reserved bound. That is retained as consumed debt, `over_limit` is set in the status, and new requests are refused until the window ends. For token profiles the observed overrun also quarantines the binding.

The bound is conservative in the other direction: because reservations are worst-case, a request can be refused while actual spend so far is below the limit.

**Streams and unknown usage.** A stream that ends without terminal usage, or whose caller leaves before the provider has reported it, retains its reservation as held exposure in the `unknown` state (`client_disconnected` if the caller left). A complete answer without usage is still delivered; its reservation stays held all the same. By default an unknown attempt stays held until an operator reconciles it (`aiplex quota unknown` / `reconcile-plan` / `reconcile-apply`). Two settings, `AIPLEX_QUOTA_CLIENT_DISCONNECT_SETTLE_AFTER` and `AIPLEX_QUOTA_UNKNOWN_AUTO_EXPIRE_AFTER`, let such attempts end by age instead. The attempt is then settled for good with what the provider reported before the call ended or, where that is less, with an estimate from the text of the request and of the answer so far. Read [calls without a final usage report](quotaplex-integration.md#calls-without-a-final-usage-report) for the rules and the limits of the estimate before you turn one on.

Requests settled with an estimate are part of `spent` and are counted in `estimated_requests`. Each such settlement also counts in `aiplex_quota_auto_reconciled_total`. Personal budget views (`GET /api/v1/me/budgets`, `aiplex me budgets`, and Console `/me`) surface `unknown_held` and `unknown_attempts` per budget/window, and Console progress meters reflect committed exposure (`spent + held`) rather than `spent` alone so callers understand why a budget is refusing calls while held exposure is pending. [Quota administration](quotaplex-administration.md) describes reviewed manual reconciliation.

**Cached responses and routed attempts.** An answer served from the [response cache](reliability-and-routing.md#response-cache) takes the quota lease and settles it as one request with every money meter at zero: request-count budgets draw one, cost and token budgets draw nothing, and the record still lists the budgets it was admitted under. Each attempt of a routed model takes its own admission, so it draws from the caller's budgets like any request; an attempt whose connection was never established settles at zero and draws nothing, and a quota or budget denial is final unless the model sets `fallback.on_quota_denied: next_backend` (see [reliability and routing](reliability-and-routing.md#grants-quota-and-capacity-per-attempt)).

## Thresholds and status

When settled consumption reaches a configured threshold, QuotaPlex records a threshold event in the budget's counter for that window. The list is bounded by the threshold set (at most 8), resets with the window, and is read through the status route. Reaching a threshold of 50% or more also sends one `budget.threshold.*` alert to the tenant's [alert webhooks](alerts.md) when the usage is booked. Lower thresholds are only recorded. AIPlex sends no email.

`GET /api/v1/budgets/{id}/status` returns the current window's counters (and `windows[]` per-window status entries when `windows[]` is configured). Direct members of `per_principal` and `per_actor` budgets read their own counter by default. Operators may inspect an explicit partition with `?scope_key=<key>`.

For compound budgets, pass `--scope-key` to `aiplex budgets status` or `?scope_key=<key>` to the API. Direct members can read their own compound partition when they match the budget on that route. The key is `principal-model:<principal>/<provider>/<model>` or `principal-project:<principal>/<project>`. Encode each value as a URL path segment before joining with `/`, using Go's `url.PathEscape` or the equivalent. When using HTTP directly, also query-encode the entire key. For example, a canonical model ID `org/model` becomes `org%2Fmodel` inside the key. The model in a compound key also selects applicable model-scoped adjustments. The unscoped `aiplex me budgets` view reports compound counters as unavailable.

| Field | Who sees it |
| --- | --- |
| `limit`, `spent`, `reserved`, `remaining`, `window`, `windows`, `partition`, `over_limit`, `include_tool_calls` (when the cost budget counts tool calls), `include_agent_calls` (when the cost budget counts agent calls) | direct members and operators |
| `unknown_cost_requests`, `on_unknown_cost` (cost budgets), `estimated_requests` (requests in `spent` that ended without a usage report and were settled with an estimate), `thresholds`, `threshold_events`, `children` (each child's own counters), `notes` | operators |
| `top_spenders` (the ten principals with the most ledger usage in the window) | admins who ask for it |

A member is a caller who matches the budget's own members; reaching a budget only through a child does not make a caller a member of it. Anyone else gets `404`, the same answer as a missing budget. `spent` plus `reserved` plus `remaining` equals `limit` while the budget is under its limit. Amounts are exact decimal strings: whole numbers, or the cost in the currency at the money meter's scale.

The counters take the same time to read however many calls the window holds. Top spenders are different: AIPlex sums them from the usage ledger, which takes longer the more calls there are. They are therefore left out until an admin asks for them with `aiplex budgets status ID --top-spenders` or `?include_top_spenders=true`; the Console asks when an admin opens a budget. An empty list means that nobody has spent. If the ledger cannot be read, or has no record of what the counters show, the field is missing, and a note says so. The sum covers at most the newest 200,000 records of the window, and a note says when it stopped there. The ledger is written asynchronously, so `top_spenders` can lag the counters by moments.

### What a refusal reveals

AIPlex checks the maximum reservation before dispatch. If a budget cannot cover it,
the gateway returns HTTP 429 with `QUOTA_BUDGET_EXHAUSTED`, `X-Should-Retry: false`
and a `Retry-After` delay where available. A refusal does not charge the budget.

* Direct members see the budget name and ID. A positive balance can still be too small. For example, `budget "Model spend" (models) has 5.239054 USD remaining, below this call's maximum reservation of 5.270000 USD`. If other calls hold a part of the budget, the message goes on with `; 4.130000 USD is reserved for calls that are not settled`. Those calls still run, or they ended [without a usage report](quotaplex-integration.md#calls-without-a-final-usage-report).
* The model gateway and both tool routes return both amounts in `X-Aiplex-Remaining` and `X-Aiplex-Reservation`. Each value is an exact decimal, one space and the currency or unit. Both come from the admission transaction. If several windows refuse the call, the window with the longest retry delay supplies both values. Older decisions without this snapshot omit the headers on replay.
* On HTTP 429 the Go, Python and TypeScript SDKs use the local `X-Aiplex-Error-Code: QUOTA_BUDGET_EXHAUSTED` marker to recognize provider-native aliases such as `insufficient_quota`. Error details include `automatic_retry: false` and any available `budget_id`, `remaining`, `reservation` and `self_service_topup_url` (including inside `google.rpc.ErrorInfo.metadata` on Google GenAI, Business AI Code, Cloud Code PA, and Vertex responses). Use the delay to recheck the balance before attempting another call. A provider can also return `insufficient_quota` on its own, so the alias alone cannot identify a local refusal.
* A caller who reaches a budget only through a child learns the child's name, and reads the parent's `refusal_message` if it has one. AIPlex withholds the parent ID, name and amounts.
* A `budget.exhausted` alert has the same amounts in its summary, unless the whole allowance is spent. Only then does it report 100%.
* **HTTP `429` self-service top-up deep-links (`self_service_topup_url`) and emergency-block budgets.** When configured via tenant spec `self_service_topup_url` (validated `http://` or `https://` URL up to 512 UTF-8 bytes without userinfo, control characters, whitespace, or backslashes) or `AIPLEX_SELF_SERVICE_TOPUP_URL` (falling back to `<AIPLEX_PUBLIC_URL>/me/budgets`), direct `QUOTA_BUDGET_EXHAUSTED` refusals attach a `?request_topup=1&budget_id=<id>` deep-link in `X-Aiplex-Top-Up-URL`, `Link: <url>; rel="quota-topup"`, `X-Aiplex-Budget-ID`, and protocol-native JSON error payloads (`self_service_topup_url` on OpenAI and Anthropic error objects; `google.rpc.ErrorInfo.metadata.self_service_topup_url` on Google GenAI, Business AI Code, Cloud Code PA, and Vertex responses), across both Access Point Gateway and Envoy `ext_proc` paths. Indirect ancestor refusals keep `X-Aiplex-Top-Up-URL` and `Link` without `budget_id` or `X-Aiplex-Budget-ID` so hidden ancestor budget IDs remain undisclosed. A budget with `self_service_topup: false` (CLI `--self-service-topup=false`) sends no link, on its own refusals and on those of callers who reach it through a child, and refuses `POST /api/v1/me/top-up-requests`. Its `refusal_message` (CLI `--refusal-message`, up to 512 characters) comes first in the error message of both, followed by AIPlex's own explanation in parentheses. Use the two together for an emergency block.

## Preview

`POST /api/v1/budgets/preview` (admin) answers which budgets a hypothetical request would draw from and why, without changing anything. The body accepts `subject` (`principal`, `groups`, `actor_groups`, `agent`, `client`), optional `access_point` (its `project` label applies), `plane` (`llmplex` default, `mcplex`, `a2aplex`, or `skillsplex`), `provider`, `surface`, and `model`, plus an optional `draft` budget (validated exactly like a save and evaluated alongside existing budgets before applying with `PUT`). The subject is hypothetical: nothing in it is verified. With `plane: mcplex`, a cost budget that sets `include_tool_calls: true` is listed in `draws` (while one without it appears under `skipped`).

The response returns HTTP `200` with:

* `draws[]`: each winning or shared budget the call would draw from, including `reasons[]` (`group:...`, `surface:...`, `model:...`, `model_prefix:...`), `window_start`, `window_end`, and (for multi-window budgets) `resolved_windows[]` (`window_id`, `window_start`, `window_end`, `unit`, `currency`, `limit`).
* `superseded[]` and `override_groups[]`: per-`override_group` resolution (`winner_id`, `winner_precedence`, `superseded[]`, `conflict`).
* `conflicts[]` and `notes[]`: if two or more matching budgets in the same `override_group` tie at the highest `precedence`, preview returns HTTP `200` with `conflicts[]` (`override_group`, `precedence`, `budget_ids`, `message`), drops the ambiguous group from `draws[]`, and emits a note warning that a real request would fail closed with `409 QUOTA_BUDGET_AMBIGUOUS`.

```sh
aiplex budgets preview --group platform-eng --access-point ide
aiplex budgets preview --group platform-eng --surface vertex-shared --model gemini-2.5-pro
aiplex budgets preview --group platform-eng --plane mcplex
aiplex budgets preview --group platform-eng -f new-budget.yaml
```

## API

The verified binding selects the tenant. Writes use `If-Match` revisions like other resources.
A [budget adjuster](authorization.md) needs the `budget_adjuster` role and
an exact `aiplex:budget:adjust:<tenant>:<budget>` grant for each named budget.
This role cannot change a budget definition, modify an override group or decide
a developer's top-up request.

| Route | Access | Purpose |
| --- | --- | --- |
| `GET /api/v1/budgets` | admin, deployer | List budgets with revisions. |
| `GET /api/v1/budgets/{id}` | admin, deployer, budget adjuster | One budget. The `ETag` is its revision. |
| `PUT /api/v1/budgets/{id}` | admin | Create (`If-Match: 0`) or replace. Validation errors name the field (`limit/currency`, `parent`, `window/kind`, and so on). |
| `DELETE /api/v1/budgets/{id}` | admin | Delete (`If-Match: <revision>`). `409 BUDGET_HAS_CHILDREN` while it has children. Counters stay until their windows end. |
| `POST /api/v1/budgets/preview` | admin | The dry run above. |
| `GET /api/v1/budgets/{id}/status` | any verified caller (admin for `include_top_spenders` and `include_zero_usage_seats`) | Counters; scoped as described (`?scope_key=...` for operators inspecting partitions; admins may pass `?include_top_spenders=true`, and `?include_zero_usage_seats=true[&roster_id=...]` on shared or `per_principal` budgets for up to 1,000 zero-usage seat rows). |
| `GET /api/v1/budgets/{id}/adjustments` | admin, deployer, budget adjuster | List per-principal/actor `budget-adjustment` resources targeting `{id}` (optional `?scope_key=...`, or `?limit=&cursor=` for prefix-indexed paginated `Page` responses). |
| `PUT /api/v1/budgets/{id}/adjustments` | admin, budget adjuster | Create or replace (`If-Match`) a `budget-adjustment` for `{id}` (`?scope_key=...`). |
| `POST /api/v1/budgets/{id}/adjustments:bulk` | admin, budget adjuster | Idempotent batch apply (`dry_run` optional) for up to 20,000 per-principal or per-scope adjustments (`16 MiB` limit, chunked under 250-op storage batches). |
| `DELETE /api/v1/budgets/{id}/adjustments/{adj_id}` | admin, budget adjuster | Delete an adjustment at `If-Match` (also mounted as `/{id}/adjustments/{adj_prefix}/{adj_digest}`). |
| `POST /api/v1/budgets/{id}/top-ups` | admin, budget adjuster | Atomically append an expiring `top_up` entry to a partitioned budget adjustment. |
| `GET /api/v1/budgets/override-groups/{group}/adjustments` | admin, deployer | List adjustments targeting partitioned members of `override_group` (optional `?scope_key=...`, or `?limit=&cursor=` paginated `Page`). |
| `PUT /api/v1/budgets/override-groups/{group}/adjustments` | admin | Create or replace an adjustment targeting `override_group`. |
| `POST /api/v1/budgets/override-groups/{group}/adjustments:bulk` | admin | Chunked bulk `replace`, deterministic `top_up`, or `delete` across members targeting `override_group`. |
| `DELETE /api/v1/budgets/override-groups/{group}/adjustments/{adj_id}` | admin | Delete an `override_group` adjustment at `If-Match` (also supports `/{adj_prefix}/{adj_digest}`). |
| `POST /api/v1/budgets/override-groups/{group}/top-ups` | admin | Atomically append an expiring `top_up` entry targeting `override_group`. |
| `GET /api/v1/me/budgets` | any verified caller | Caller's direct effective budgets (`tier_category`, `counters`, `active_top_ups`, `can_request_top_up`, `survey_questions`, `top_up_url`). |
| `GET /api/v1/me/usage` | any verified caller | Principal-scoped usage breakdown (`403 ME_SCOPE_FORBIDDEN` if `?principal_id=` differs). |
| `GET /api/v1/me/top-up-requests` | any verified caller | List the caller's own self-service top-up requests. |
| `POST /api/v1/me/top-up-requests` | any verified caller | Submit a self-service top-up request (`tur_<24-hex>`) on a `per_principal` budget. |
| `GET /api/v1/top-up-requests` | admin, deployer, configured approver groups | List visible top-up requests (`status`, `principal_id`, `budget_id`, `limit`). |
| `GET /api/v1/top-up-requests/{id}` | requester, admin, deployer, approver | Fetch one top-up request including decision/receipt fields. |
| `POST /api/v1/top-up-requests/{id}/decide` | admin, deployer, configured approver groups | Atomically approve or reject a pending request (`approve` \| `reject`) with Ed25519 `TopUpReceipt`. |

Each replica caches budget definitions for 5 seconds. A local write invalidates the cached tree and forces any in-flight refresh of that tree to read again before publishing or using its result. A replica that cannot refresh keeps using its previous tree for at most 30 more seconds, then refuses requests (`503 QUOTA_BUDGETS_UNAVAILABLE`). Saved budgets that do not validate also refuse requests until fixed, for example a tree broken by concurrent edits or a budget with a field that this release does not know. The refusal covers every call of the tenant, because such a budget no longer says which calls it limits. `aiplex doctor` names the budget and the reason (`BUDGETS_UNREADABLE`). `aiplex budgets list` shows `unknown` for the values of a budget with a field that it does not know, and names the field on stderr. `aiplex budgets get <id> -o yaml` prints the budget as it is stored. Replace it with `aiplex budgets update <id> -f <file>` or delete it. If the file has no revision, the command first prints the limit, windows, parent and members that it replaces.

### Partition overrides and expiring top-ups (`budget-adjustment`)

Tenants remain bounded to at most 128 budget resources, 4 tree levels, 8 windows per budget, and 256 draws per demand (fitting within Firestore's 500-write transaction limit). Partition exceptions are stored separately as `kind: budget-adjustment` resources, so they use none of the tenant's budget slots. Administrators can apply adjustments to compound partitions using their full scope key. Self-service top-up requests require `per_principal`.

- **O(1) SHA-256 lookup & prefix pagination.** Each resource ID has canonical deterministic form `<target_kind>:<target_id>/<sha256(scope_key)>`, where `target_kind` is `budget` or `override_group` and `scope_key` is `principal:<id>`, `actor:<id>`, or a compound partition key. At admission, `AdjustmentCache` issues targeted `Store.Get` reads by SHA-256 key and invalidates per tenant on writes or store `KindVersion` advances (failing closed on store errors or invalid stored specs). Listing via `?limit=&cursor=` uses key-prefix `ListPage` scans. Each adjustment holds at most 64 entries (`MaxAdjustmentEntries`).
- **Override-group batches.** `POST /api/v1/budgets/override-groups/{group}/adjustments:bulk` accepts a 32 MiB JSON body (up to 25,000 items), validates every item up front, rejects duplicate normalized `scope_key` values in one request, and commits in transactional batches bounded to `MaxBatchChunkOps` (250) and `MaxBatchChunkBytes` (4 MiB) so every transaction fits beneath Cloud Firestore's 500-write limit. `top_up` items derive a deterministic idempotent entry ID (`bulk-<sha256[:24]>`) from `batch_id` + `scope_key`, returning `409 TOP_UP_CONFLICT` if reused with a different payload.
- **Precedence without counter loss (`counter_scope: "override_group"`).** Setting `counter_scope: "override_group"` on partitioned budgets in an `override_group` sets QuotaPlex `CounterID` to `override-group:<group>`. Moving a principal from one tier budget to another in that group updates the effective limit without resetting or splitting spent/reserved/threshold counters.
- **`override_limit` vs expiring `top_up`.** `override_limit` replaces the matching window limit using specificity scoring (`target_kind == "budget"` adds `+8`, `model` adds `+4`, `window_start` adds `+2`, `window_id` adds `+1`; an equal highest specificity tie fails closed as ambiguous). Additive `top_up` entries increase effective allowance without changing counter or draw identity and automatically stop contributing at `expires_at`. `window_start` targeting is rejected on `rolling` windows.

The [overview](access-points.md#the-single-pane) adds a `budgets` block to a subject's and an access point's detail: the applicable budgets, whether each matches directly or through a child, and their counters. Budgets that select by group apply per request from the token's groups, which the overview cannot know; it says so in its `note`. `counters` is `unavailable` when QuotaPlex is off, never zero.

### Change a base limit while keeping portal grants

```sh
aiplex budgets top-up class-3p --scope-key alice --entry-id portal-42 --amount 6.00 --expires-in 24h
aiplex budgets adjustments set class-3p --scope-key alice --override-limit 12.00
```

Alice has a 12 USD base plus 6 USD until the grant expires, assuming a USD
budget and no other adjustments. Inline `set` reads the current adjustment,
updates the override matching `--model` and `--window-id`, and writes once
with `If-Match`. It keeps the existing entry ID and preserves every other
entry, including window-start pins. For a new selector, give `--entry-id` a
unique value if the default `override` is in use. A concurrent write or
stale `--expected-revision` fails with a conflict. Inspect the current entries
with `aiplex budgets adjustments list class-3p --scope-key alice -o json`
before retrying.

**To block all calls**, use a separate per-class request budget with no grants
or overrides for other selectors. A zero base still allows additive grants.
Inline `set` refuses zero if a positive grant or more specific override in
the same record could still apply. This check uses the CLI clock and sees
only that record. Group grants and future grants may also add headroom.

**To intentionally set a zero base and keep grants**, edit the single record
returned by `list` and apply it with `adjustments set class-3p -f record.json`.
Keep the record revision. Both `-f` and API `PUT .../adjustments` replace
the entire record and remove any entries omitted from the file. The API sets
`created_at` of an override itself: the time when its terms last changed.

### Retry a portal grant

Use the same `entry_id` on every delivery of an approved grant to
`POST .../top-ups` for a budget or override group. The key is scoped to
the tenant, target and normalized scope key. Use an absolute `expires_at`
at the pool window end if a late delivery must never cross a reset.
An omitted ID generates a new grant on each call. A `window_id` must
name a window on the budget or on at least one member of the override group.
An invalid window fails before the grant ID is consumed.

| Result | Meaning |
| --- | --- |
| `200` with `X-Aiplex-Top-Up-Status: unchanged` | Same grant. The current adjustment and its ETag are returned. The original expiry stays fixed, even for a relative lifetime or an expired entry. |
| `409 TOP_UP_CONFLICT` | An entry with this ID has different terms, such as another amount, selector, expiry or reason. `1.0` and `1.00` are the same amount. Check the approval. |
| `409 TOP_UP_RETIRED` | A previous grant with this ID was removed. Use a fresh ID only for a new approval. |
| `409 REVISION_CONFLICT` | An explicit `If-Match` failed. A precondition takes precedence over replay. |

For new keyed grants the API atomically writes the adjustment and a permanent,
hash-only marker in the same store. The marker survives replacement and deletion.
Each distinct grant adds one marker. Back up the complete adjustment namespace.
The built-in stores support this transaction. Custom stores must implement
`resources.BatchStore`. Existing grants created before this upgrade can be
replayed while present. They have no historical marker. Keep all replicas on
the new version before relying on removal protection. Bulk operations have
their own idempotency rules below.

The same claim protects new grants introduced through full replacements
and bulk writes. Retain the saved terms and attribution verbatim or remove
the grant. A new credit needs a new ID. A single top-up POST rejects a blank
or null `entry_id`. Omitting it generates a fresh ID. Use an explicit approval
ID to retry across browser reloads. At the 64-entry limit, a new single
top-up can replace one expired grant that has a durable claim. Active grants,
overrides and unmarked entries stay intact.

In override-group batches, each new credit needs two writes. A transaction
of 250 writes therefore holds at most 125 single-credit rows. A replacement
may create several claims. The receipt counts logical rows and actual chunks.

### Bulk adjustments (`adjustments:bulk`)

`POST /api/v1/budgets/{id}/adjustments:bulk` applies overrides or top-ups (`mode: "override_limit"` or `"top_up"`) to many principals or scopes. One request holds up to 20,000 rows and 16 MiB. A larger one is refused before anything is applied, and the message names the limit.

```json
{
  "idempotency_key": "batch-2026-12-sprint",
  "dry_run": true,
  "mode": "top_up",
  "unit": "cost",
  "currency": "USD",
  "expires_in_seconds": 86400,
  "reason": "release burst grant",
  "items": [
    {"scope_key": "principal:alice", "amount": "25.00"},
    {"principal_id": "bob", "amount": "25.00"}
  ]
}
```

* **Dry run.** `"dry_run": true` checks every row and changes nothing. With a key that the same request used before, it reports the rows that were applied then as `applied`. With a key that a different request used, it is refused like the real request.
* **Retries.** Repeat a request with the same `idempotency_key` until it answers. The key belongs to one request per budget: the same request returns the first result with `"replayed": true`, also after its `expires_at`, and a different one is refused with `409 IDEMPOTENCY_CONFLICT`. Requests are the same when their rows name the same scopes and amounts in the same order. `"1.0"` equals `"1.00"`, and `{"principal_id": "alice"}` equals `{"scope_key": "principal:alice"}` on a `per_principal` budget.
* **Interrupted runs.** Rows are applied in chunks, not all or nothing. The API finishes a run whose caller has gone, within 5 minutes. If the server itself stops, repeat the same request: once 6 minutes have passed since the last attempt began, it applies the rows that are missing. Until then it answers `409 BULK_ADJUSTMENT_PENDING`, with the time that is left in `Retry-After`.
* **Changes in between.** The request that finishes a run does not grant a top-up again that the run granted before, even if it was removed since. The row for a removed top-up counts as applied. If the row has its own `entry_id`, it fails with `entry_id already granted`, because another request can have granted that ID. An override that was removed since is set again. An override that was set or changed after the run first began is kept. Its row fails, or counts as applied if the row has no `entry_id` and the run had set the override before it was changed. The row for an override that 2.2.0 saved without `created_at` fails too, because the override can be newer. `expires_in_seconds` counts from the moment a row is applied, so the late rows expire later. After its `expires_at` a run cannot be finished.
* **One row per scope.** The second row for a scope fails and names the first. Only top-ups can repeat a scope, if every row for it has its own `entry_id`.
* **Ids.** A new run cannot overwrite a top-up by using its `entry_id`. Overrides update only a matching selector and leave window-start pins intact. New runs and dry runs need an expiry in the future if they have one. Top-ups without an expiry count in every window until they are removed.
* **Results.** The first response holds one result per row. The stored result keeps rows only up to 2,000 rows and 512 KiB, so a replay of a larger request has `"results_truncated": true` and totals only.

`aiplex budgets bulk-adjust` sends a larger file in parts of 1,000 rows, in order, and reports each part on stderr. Part 1 uses your `--idempotency-key`, part 2 the key with `/2`, and so on. It repeats a part without an answer for up to a minute, and stops at the first one that is refused or stays unanswered. When the [rate limit of the API](high-availability.md#per-caller-rate-limits) is reached, it says how long it waits, and then goes on. Run the same command with the same key to go on: finished parts are replayed and nothing is granted twice. If a part was interrupted, the command says from when on a repeat finishes it. A new key starts a new run, which applies every row of the file again.

`--expires-in-seconds` counts from the moment each part is applied. Use `--expires-at` for one common expiry. If top-ups have neither, the command says so before it sends them.

The exit code is `1` if a row failed or, in a dry run, is not valid, also with `-o json`. A file with a second row for a scope is refused with `2` before anything is sent. Row numbers start at 0.

If you call the API yourself, the row limit is not the only one. The SDKs give up on a request after 30 seconds unless you raise the timeout, while the server goes on. Send about 1,000 rows at a time or raise the timeout, and repeat the request with the same key.

### Self-service `/me/budgets` and receipted top-up requests

A Console top-up link selects the budget ID. The form waits for the caller's
budget response, survey questions and window selection. If the read fails,
retry it before submitting a request.

For a partitioned Business AI Code budget, `aiplex me budgets` uses model
selectors to refine the provider's default `1p_pool` display category.
A `claude-` prefix selects `3p_payg`, a `gemini-` prefix keeps `1p_pool`,
and mixed or unrecognized model families give `unknown`. This label groups
budgets for display. Check the provider's usage records for actual billing.

Developers can inspect their own budgets and request top-ups on `per_principal` budgets without admin access.

* **`GET /api/v1/me/budgets` & `GET /api/v1/me/usage`:** `/me/budgets` lists only budgets that directly apply to the signed-in caller, annotated with `tier_category` (`1p_pool`, `1p_payg`, `3p_payg`, `shared`, `unknown`), `counters` (`available` or `unavailable`; unavailable amounts stay omitted/`null`, never `0`), `active_top_ups`, `can_request_top_up` (`per_principal` only), configured `survey_questions`, and `top_up_url`. `unknown_held` and `unknown_attempts` show what the caller's unfinished calls hold, and `estimated_requests` counts those settled with an estimate. `unknown_incomplete: true` says that the first two are lower bounds: the caller has more than 2,000 open calls, one of them cannot be read, or the first audit after an upgrade has not finished. `/me/usage` returns personal usage summaries and rejects mismatched `?principal_id=` queries (`403 ME_SCOPE_FORBIDDEN`).
* **`GET/POST /api/v1/me/top-up-requests`:** Submitting a request assigns a `tur_<24-hex>` ID (`kind: budget-topup-request`), bounds `justification` (`<= 2,000` bytes) and optional `survey_responses` validated against `AIPLEX_TOPUP_SURVEY_QUESTIONS_JSON` (up to `16` questions), ties expiration to the active window end, enforces at most `1` pending request per `(principal, budget, window)` (`409 TOP_UP_DUPLICATE_PENDING`) and `5` total pending requests per principal (`409 TOP_UP_TOO_MANY_PENDING`), and emits `budget.topup.requested` alerts.

```json
{
  "budget_id": "seat-default",
  "requested_amount": "50.00",
  "justification": "release verification load test",
  "survey_responses": {"team": "platform"}
}
```

* **`GET /api/v1/top-up-requests` & atomic `POST /api/v1/top-up-requests/{id}/decide`:** Operators (`admin`, `deployer`, or groups configured via `AIPLEX_TOPUP_APPROVER_GROUPS`) inspect pending requests and decide with `{"decision": "approve", "approved_amount": "50.00", "note": "..."}` or `"reject"`. Decisions use two-phase CAS transitions (`pending -> approving -> approved|rejected` with rollback if adjustment write fails), block requester self-approval (`403 SELF_APPROVAL_FORBIDDEN`) and delegated/agent deciders (`403 TOP_UP_FORBIDDEN`), attach an Ed25519 `TopUpReceipt` (`key_id`, `payload_sha256`, `signature`, `signed`), record `topup.approved`/`topup.rejected` audit events, invalidate `AdjustmentCache`, and emit `budget.topup.decided` alerts.

```json
{
  "decision": "approve",
  "approved_amount": "25.00",
  "note": "approved for release sprint"
}
```

## Usage ledger

A ledger record carries `budget_ids`: the budgets the attempt drew from (its own and every ancestor), set only for an attempt that was dispatched. `aiplex usage summary --by budget` and `GET /api/v1/usage/summary?group_by=budget` group by budget, and `--budget` / `budget_id` filter records. Only **managed** records have budgets: records reported through OTLP ingest (`source=reported`) never drew from a budget, so `--by budget` and `--budget` count managed records only, the default managed/reported source split does not apply to them, and the summary says so in its notes. A record that drew from several budgets is counted in each group, so budget groups overlap by design (a child's spend is also its parent's) and do not sum to the total. Requests refused by a budget have no attempt and appear in the group with an empty budget.

The ledger and the counters agree on requests and on cost when both come from the quota policy and the call ended with a usage report. The ledger entry of a call is written when it ends and does not change: a call that is [settled by age](quotaplex-integration.md#calls-without-a-final-usage-report) or by a reviewed correction appears in the counters with that cost, and in the ledger with an unknown cost. A call of a [replica that was killed](quotaplex-integration.md#replicas-that-stop-in-the-middle-of-a-call) has no ledger record. They are separate records with separate price sources: the ledger's `cost` for a record is QuotaPlex's settled money when the policy priced the attempt, and otherwise an estimate from the ledger's own price resources (basis `estimated`). A request admitted under `allow_and_flag` is unknown cost to the budget but can still carry an estimate in the ledger. The end-to-end test reconciles counters and ledger for a sequence that includes an unpriced request.

## Command line

```sh
aiplex budgets create platform --name "Platform team" --unit cost --currency USD --amount 250.00 --window month --group platform-eng
aiplex budgets create platform-chat --parent platform --unit tokens --amount 20000000 --window week --access-point ide
aiplex budgets create entra-eng --unit tokens --amount 5000000 --window month --group eng --group-provider entra
aiplex budgets create vertex-1p --unit cost --currency USD --amount 50.00 --window 336h --anchor 2026-03-10T06:00:00Z --surface vertex-shared --model-prefix gemini- --group platform-eng
aiplex budgets list
aiplex budgets get platform
aiplex budgets update platform --amount 400.00 --add group=data-eng
aiplex budgets update vertex-1p --anchor 2026-04-01T00:00:00Z --add model=count-tokens
aiplex budgets update vertex-1p --clear-anchor        # reverts tumbling anchor to 2024-01-01T00:00:00Z
aiplex budgets update vertex-1p --surface vertex-shared --model-prefix gemini- --add model=gemini-3.8-flash-low
aiplex budgets update platform --include-tool-calls          # count tool calls too; =false turns it off
aiplex budgets status platform
aiplex budgets status seat-default --scope-key alice
aiplex budgets preview --group platform-eng --access-point ide
aiplex budgets preview --group platform-eng --surface vertex-shared --model gemini-2.5-pro
aiplex budgets delete platform --yes
aiplex who user <principal-id>          # includes the budgets that apply

# Per-principal / per-actor overrides and expiring top-ups
aiplex budgets adjustments list seat-default
aiplex budgets adjustments list --override-group dev-pool --scope-key alice
aiplex budgets adjustments set seat-default --scope-key alice --override-limit 150.00 --unit cost --currency USD --model gemini-2.5-pro --reason "launch week"
aiplex budgets adjustments set --override-group dev-pool --scope-key principal:bob -f adjustment.json
aiplex budgets adjustments delete seat-default --scope-key alice --yes
aiplex budgets adjustments delete --override-group dev-pool --adj-id <canonical-id> --expected-revision 2 --yes
aiplex budgets top-up seat-default --scope-key alice --amount 25.00 --expires-in 24h --reason "incident response"
aiplex budgets top-up --override-group dev-pool --scope-key principal:bob --amount 100.00 --expires-at 2026-12-31T23:59:59Z

# Metering basis (gross pre-discount list price vs default net) & 20k bulk adjustments
aiplex budgets create track-3p-gross --name "3P gross cap" --unit cost --currency USD --metering-basis gross --amount 500.00 --window month --group eng-3p
aiplex budgets bulk-adjust seat-default -f bulk-topup.json --mode top_up --unit cost --currency USD --expires-in-seconds 86400 --dry-run
aiplex budgets bulk-adjust seat-default -f bulk-topup.json --mode top_up --unit cost --currency USD --expires-in-seconds 86400 --idempotency-key batch-2026-12

# Developer self-service headroom & manager receipted approval queue
aiplex me budgets
aiplex me usage --bucket day --since 7d --billing-tier 3p_payg
aiplex me top-up-request --budget seat-default --amount 25.00 --justification "release sprint" --survey team=platform
aiplex me top-up-requests --status pending
aiplex top-ups list --status pending
aiplex top-ups approve tur_0123456789abcdef01234567 --amount 25.00 --note "approved for release"
aiplex top-ups reject tur_0123456789abcdef01234567 --note "outside sprint allowance"
```

Note that `counter_scope` (`"budget"` | `"override_group"`), multi-window `windows[]`, calendar `day_of_month` / `weekday` / `reset_hour`, and `include_skill_calls` are configured in JSON/YAML budget specs via `-f <file>` (`aiplex budgets create -f ...` / `update -f ...`) rather than standalone CLI create/update flags. On `update`, `--add` and `--remove` accept `KIND=VALUE` for `group`, `user`, `agent`, `client`, `access-point`, `project`, `provider`, `surface`, `model`, and `model-prefix`.

## Non-Uniform Custom Group Windows & 1P/3P Split Playbook

Enterprise teams rolling out Google 1P models (`gemini-*`) alongside 1P-hosted 3P models (`claude-*`) on shared Vertex AI and Business AI Code surfaces often need distinct billing cycles, burst vs monthly limits, and separate 1P/3P allowance pools:

1. **Shared organizational parent (`parent`).** Put an org-wide USD cap at the root (`org-ai-cap`) with empty `members` so every matching leaf budget draws from it automatically.
2. **Non-uniform refresh windows (`counter_scope: "budget"`).** When budgets in the same `override_group` change window geometry across tiers (for example a default `5h` rolling + `14d` custom-anchored tumbling + `day_of_month: 15` monthly schedule vs a higher-precedence sprint tier), set `counter_scope: "budget"` so QuotaPlex does not require matching window IDs and anchors across the group. Use a non-DST IANA timezone (`Asia/Singapore`, `Asia/Tokyo`, `Asia/Kolkata`, or `UTC`) for `calendar` resets so local reset boundaries never fail validation across `2024..2027`.
3. **Separate 1P vs 3P tracks (`members.surfaces` + `members.model_prefixes`).** Scope the 1P and 3P `override_group` tracks to the same shared surfaces (`"surfaces": ["vertex-shared", "baic-global"]`) while splitting by `"model_prefixes": ["gemini-"]` vs `"model_prefixes": ["claude-"]`.
4. **Fail closed on unpriced models and utility calls (`on_unknown_cost: "deny"` + QuotaPlex `price_books`).** Under `on_unknown_cost: "deny"`, every model and utility/control operation that can match a cost budget must appear in the operator's `AIPLEX_QUOTA_FILE` `price_books` (including lightweight utility models like `gemini-3.8-flash-low` and zero-priced control endpoints with `"numerator": 0, "denominator": 1`), because missing prices fail closed with `403 QUOTA_BUDGET_COST_UNKNOWN`. Pair budgets with [access policies](access-policies.md) (`aiplex policies deny-model` / `allow-model`) to enforce which groups can invoke 3P vs 1P models.

### 1. Create the org parent and custom-window 1P/3P track specs

Save each specification under the name above it.

`org-ai-cap.json`, the shared parent:

```json
{
  "id": "org-ai-cap",
  "display_name": "Organization AI USD cap",
  "limit": {"unit": "cost", "currency": "USD", "amount": "50000.00"},
  "window": {"kind": "calendar", "unit": "month", "time_zone": "Asia/Singapore", "day_of_month": 15, "reset_hour": 0},
  "on_unknown_cost": "deny",
  "thresholds": [50, 80, 95, 100]
}
```

`track-1p-default.json`, with a rolling window of 5 hours, a tumbling window of 14 days that has its own anchor, and a calendar month that begins on the 15th:

```json
{
  "id": "track-1p-default",
  "display_name": "1P Gemini engineering allowance",
  "parent": "org-ai-cap",
  "partition": "per_principal",
  "override_group": "eng-1p-gemini",
  "counter_scope": "budget",
  "precedence": 10,
  "windows": [
    {
      "id": "burst-5h",
      "limit": {"unit": "cost", "currency": "USD", "amount": "15.00"},
      "window": {"kind": "rolling", "hours": 5}
    },
    {
      "id": "sprint-14d",
      "limit": {"unit": "cost", "currency": "USD", "amount": "120.00"},
      "window": {"kind": "tumbling", "hours": 336, "anchor": "2026-03-10T06:00:00Z"}
    },
    {
      "id": "cycle-m15",
      "limit": {"unit": "cost", "currency": "USD", "amount": "240.00"},
      "window": {"kind": "calendar", "unit": "month", "time_zone": "Asia/Singapore", "day_of_month": 15, "reset_hour": 0}
    }
  ],
  "members": {
    "groups": [{"source": "corp-oidc", "id": "eng-all"}],
    "surfaces": ["vertex-shared", "baic-global"],
    "model_prefixes": ["gemini-"]
  },
  "on_unknown_cost": "deny",
  "thresholds": [50, 80, 100]
}
```

`track-1p-sprint.json`, a tier of higher precedence for the sprint cohort. `counter_scope: "budget"` lets it have other windows:

```json
{
  "id": "track-1p-sprint",
  "display_name": "1P Gemini sprint cohort",
  "parent": "org-ai-cap",
  "partition": "per_principal",
  "override_group": "eng-1p-gemini",
  "counter_scope": "budget",
  "precedence": 20,
  "windows": [
    {
      "id": "sprint-7d",
      "limit": {"unit": "cost", "currency": "USD", "amount": "180.00"},
      "window": {"kind": "tumbling", "hours": 168, "anchor": "2026-03-10T06:00:00Z"}
    },
    {
      "id": "cycle-m15",
      "limit": {"unit": "cost", "currency": "USD", "amount": "450.00"},
      "window": {"kind": "calendar", "unit": "month", "time_zone": "Asia/Singapore", "day_of_month": 15, "reset_hour": 0}
    }
  ],
  "members": {
    "groups": [{"source": "corp-oidc", "id": "eng-launch-cohort"}],
    "surfaces": ["vertex-shared", "baic-global"],
    "model_prefixes": ["gemini-"]
  },
  "on_unknown_cost": "deny",
  "thresholds": [50, 80, 100]
}
```

`track-3p-claude.json`, a separate allowance for 3P models on the same surfaces:

```json
{
  "id": "track-3p-claude",
  "display_name": "3P Claude on Vertex / BAIC",
  "parent": "org-ai-cap",
  "partition": "per_principal",
  "override_group": "eng-3p-claude",
  "counter_scope": "budget",
  "precedence": 10,
  "limit": {"unit": "cost", "currency": "USD", "amount": "80.00"},
  "window": {"kind": "calendar", "unit": "month", "time_zone": "Asia/Singapore", "day_of_month": 15, "reset_hour": 0},
  "members": {
    "groups": [{"source": "corp-oidc", "id": "eng-3p-eligible"}],
    "surfaces": ["vertex-shared", "baic-global"],
    "model_prefixes": ["claude-"]
  },
  "on_unknown_cost": "deny"
}
```

```sh
aiplex budgets create org-ai-cap -f org-ai-cap.json
aiplex budgets create track-1p-default -f track-1p-default.json
aiplex budgets create track-1p-sprint -f track-1p-sprint.json
aiplex budgets create track-3p-claude -f track-3p-claude.json
```

### 2. Price every 1P, 3P, and utility model in QuotaPlex `price_books` and gate RBAC

Ensure your `AIPLEX_QUOTA_FILE` policy includes `price_books` entries for frontier models, lightweight utility models, and zero-priced control calls (see [Google native agent governance](google-agent-governance.md#1p-and-1p-hosted-3p-governance-end-to-end) for a full policy skeleton):

```sh
# Deny 3P Claude models for contractors via CEL AccessPolicy while keeping 1P Gemini open
aiplex policies deny-model contractors-no-3p \
  --group contractors --group-provider corp-oidc \
  --surface vertex-shared --surface baic-global \
  --model "claude-*" \
  --message "contractors are restricted to approved 1P Gemini models"
```

### 3. Preview windows, detect ties, and issue expiring `top_up` grants

Use `POST /api/v1/budgets/preview` before saving changes so you see the exact resolved window boundaries (`window_start`, `window_end`, `resolved_windows[]`), which override tier won, which lower-precedence tier was superseded, and whether two budgets tie at equal highest `precedence`:

```sh
curl -sS -X POST "$AIPLEX_URL/api/v1/budgets/preview" \
  -H "Authorization: Bearer $AIPLEX_ADMIN_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{
    "subject": {
      "principal": "principal-alice",
      "groups": [
        {"source": "corp-oidc", "id": "eng-all"},
        {"source": "corp-oidc", "id": "eng-launch-cohort"},
        {"source": "corp-oidc", "id": "eng-3p-eligible"}
      ]
    },
    "plane": "llmplex",
    "surface": "vertex-shared",
    "model": "gemini-3.8-flash-low"
  }' | jq '{surface, draws: [.draws[] | {id, reasons, window_start, window_end, resolved_windows}], superseded, override_groups, conflicts, notes}'
```

For Alice on `gemini-3.8-flash-low` (`model_prefix:gemini-`):

* `draws[]` lists `track-1p-sprint` (`precedence: 20`, with `resolved_windows[]` showing the custom `2026-03-10T06:00:00Z`-aligned 7d `window_start`/`window_end` and the 15th-of-month `Asia/Singapore` boundary) plus its ancestor `org-ai-cap`, while `track-3p-claude` is skipped (model mismatch).
* `superseded[]` and `override_groups[]` show `track-1p-default` (`precedence: 10`) superseded by `winner_id: "track-1p-sprint"` (`winner_precedence: 20`).
* If a `draft` budget also shares `override_group: "eng-1p-gemini"` and `precedence: 20` with `track-1p-sprint`, preview returns HTTP `200` with `conflicts[]` (`{"override_group": "eng-1p-gemini", "precedence": 20, "budget_ids": ["track-1p-sprint", "track-1p-tie"], "message": "..."}`), drops `eng-1p-gemini` from `draws[]`, and emits a `notes[]` warning that `"a real request would be refused with 409 QUOTA_BUDGET_AMBIGUOUS: ..."`.

When an on-call engineer exhausts their `sprint-7d` (or `burst-5h`) window without migrating tiers, append an expiring `top_up` targeted by `--override-group` (or budget ID) and `--scope-key`; existing `spent` and `reserved` counters stay intact and the extra allowance vanishes automatically at `expires_at`:

```sh
aiplex budgets top-up --override-group eng-1p-gemini \
  --scope-key principal:principal-alice \
  --amount 25.00 --window-id sprint-7d --expires-in 12h \
  --reason "on-call incident burst"
```

`create` refuses an ID that already exists. `create --update` replaces the whole specification of the existing budget at its current revision (the CLI reads it for you): members, the parent and any other field you do not give again are removed, a field with a default (such as the alert thresholds) returns to it, and the output says `Replaced budget …`. `update` changes only the fields you name and keeps the rest; the output says `Updated budget …`. `update -f <file>` replaces the whole specification from the file (then applies any other flags), and the output says `Replaced budget …`. Every write is conditional: a new budget is written at revision 0 (it must not exist), and the others at an expected revision (`If-Match`), so a concurrent change is rejected (exit 5) rather than overwritten. With `-o json` each prints the saved record.

The expected revision of a whole-specification write (`update -f`, `create --update`) is pinned when you supply it and read for you otherwise:

* A file that is the record `aiplex budgets get <id> -o yaml` prints carries the revision it was read at. That revision is sent as it is, and the current one is not read, so `get -o yaml`, edit, `update -f` refuses to replace a change made in between. `create` without `--update` refuses a record with a positive revision before any request (exit 2).
* `--expected-revision N` pins `N` explicitly. It must agree with a record's revision (exit 2 otherwise). On `update` it needs `-f` and a positive `N`; on `create` a positive `N` needs `--update`, and `0` requires that the budget does not exist.
* Without either, a bare specification and `create --update` from flags are written at the revision read just before the write.

The output of these writes adds a line such as `Expected revision 4, from the file (pinned).` or `Expected revision 4, read just before the write.` `update` without `-f` changes the named fields of the budget it reads and writes at that revision; it takes no `--expected-revision`.

Group names and user subjects (`create --group/--user`, `update --add/--remove group=…/user=…` and `preview --group/--user`) are qualified with the identity provider you are signed in to, as for `access-points create --allow-groups`: a group's `source` is derived from that provider's issuer and principal pool, and a subject becomes the principal ID the server derives from the same issuer and pool. The human output names them: `Group and user members were resolved against your own identity provider <issuer> (pool <pool>); use --group-provider <user-provider-id> for another.` A group from one identity provider never matches a same-named group of another, so a budget for another provider's group must name that provider. `--group-provider <user-provider-id>` does: the CLI reads the [user identity provider](user-identity-federation.md)'s `issuer` and `principal_pool` (`GET /api/v1/identity/user-providers/{id}`) and qualifies every group and user subject of the command with them, as the server does for a user that provider verified. A provider that does not exist is refused with exit code 4 before anything is written. With `--group-provider`, give users by subject or `principal-…` ID: an email known to the usage ledger cannot be tied to a provider, so any value containing `@` is refused, and a subject that contains `@` must be given as its `principal-…` ID. The flag without any group or user is a usage error. `delete` needs `--yes` without a terminal. The generated CLI reference lists every flag (`aiplex budgets --help`).

## Replicas and restart

Counters are QuotaPlex counters, so they have QuotaPlex's durability and sharing:

* With a shared durable PostgreSQL or Firestore quota store, counters are shared by API replicas and survive restarts. Admission is a store transaction, so concurrent reservations cannot jointly exceed the applicable budget. Actual usage above a provider's attested bound remains an overrun and can create debt.
* Every call that matches a budget changes the same counter. On PostgreSQL those calls wait for each other for the length of one commit; the [load test](production-qualification.md#calls-that-share-one-budget) shows what one tenant-wide budget carried on a small database. On Firestore the write rate of a single document bounds the call rate of a tenant-wide budget.
* SQLite also persists counters, using a local database file. It is not a shared multi-host database deployment. See [storage backends](storage-and-databases.md) for backend selection and qualification limits.
* With the process-local store (explicit development mode only), counters live in one process and are lost on restart. Under `aiplex dev` the resource store is in memory too, so a restart also forgets the budgets.
* The definition cache normally refreshes after 5 seconds. A failed store refresh may reuse the last valid definition for another 30 seconds; after that admission fails closed. Invalid definitions retire the cached tree immediately. Budget edits and reductions are therefore not instantaneous across replicas.

Budget draws on the Firestore store have been exercised against the Firestore emulator only (the `Firestore emulator` CI job runs `TestQuotaEmulatorBudget*` in `internal/registry`). With two engines on two clients of one database, for each unit (requests, tokens, cost): concurrent admit-and-settle never admitted more than the limit, a settlement replayed on the second engine or issued by both at once charged once, aborted holds returned exactly once, each threshold was recorded once, requests of unknown cost under `allow_and_flag` were counted as unknown and added no spend, and a new client over the same database saw identical balances and could settle holds taken before the restart. The tests use at most 4 concurrent callers on one counter: the emulator's transactions on a single hot document back off for seconds under contention, and a few dozen simultaneous callers exhausted the SDK's retries (a refusal, never an overshoot). Managed Firestore, its latency and contention limits, restore and failover behaviour of the store are not validated here; see the [production qualification](production-qualification.md) and [QuotaPlex requirements and limits](quotaplex-prerequisites.md).

## Local development

| Start the mock stack | What you can enforce |
| --- | --- |
| `aiplex dev --quota` | Request budgets across the seeded model, tool and agent bindings. |
| `aiplex dev --quota-tariff` | Request budgets plus USD cost budgets. A request on any seeded mock model surface (`local-models`, `local-models-b`, `local-messages`, `local-responses`, `local-gemini`) costs USD 0.001, and a call on either seeded tool connection (`local-tools`, `local-tools-keyed`) costs USD 0.002. |

Both modes use in-memory counters. The tariffs are fixtures for exercising admission and settlement. Real prices and token bounds come from the operator policy. Run the [budget examples](../examples/budgets/README.md) to exhaust a request allowance or share USD 0.003 across one model call and one tool call.


## Not implemented, and not validated

* **Notifications beyond alert webhooks.** Threshold events (`budget.threshold.*`), exhaustions (`budget.exhausted`), and top-up workflow events (`budget.topup.requested`, `budget.topup.decided`) go to [alert webhooks](alerts.md), which can send Slack and PagerDuty payloads. There is no email and no other built-in notification.
* **Cross-currency roll-up** and currency conversion. A tree's cost budgets share one currency.
* **Forecasting** and burn-rate projection.
* **Agent-internal work, and tool/agent tokens.** Token budgets never count tool calls (`include_tool_calls` is `cost` only), and count managed `a2aplex` agent or `skillsplex` skill calls only when `include_agent_calls` / `include_skill_calls` is enabled (priced/metered at the policy boundary; opaque internal model or tool work inside a remote agent is not observed).
* **Tool-internal work.** Managed tool-usage bindings meter response bytes and elapsed milliseconds. Internal provider work such as rows scanned requires a separate trusted meter.
* **Budgets without QuotaPlex.** Direct provider, Envoy and other paths that bypass managed dispatch are not metered unless explicitly routed through `/api/v1/egress/evaluate` and `/settle`, as for all of QuotaPlex.
* **Live validation.** Budgets (including `metering_basis` `net` vs `gross`, `window.anchor` custom-anchored tumbling windows, `members.surfaces` / `members.model_prefixes` splits, multi-window `windows[]`, `calendar` `day_of_month` / non-DST zones, aligned `rolling` windows of up to 32 sub-buckets, `partition` counters, `override_group` precedence, `counter_scope: "override_group"` and `"budget"`, `POST /api/v1/budgets/preview` conflict diagnostics, `budget-adjustment` `override_limit` / expiring `top_up` rules, 20,000-row idempotent `adjustments:bulk`, `/me/*` & two-phase CAS Ed25519-receipted top-ups, and HTTP `429` `self_service_topup_url` deep-links) are exercised under `-race` with in-memory/SQLite/PostgreSQL stores, loopback Envoy `ext_proc` streams, mock upstreams, and placeholder prices (plus the non-race `TestQuotaPlexScale4kConcurrentPrincipalsSub5msP99` 4,000-principal `< 5ms` p99 benchmark). Counters against managed Firestore (only the emulator was exercised for base budgets, see above), real provider usage, live IdPs, live Envoy clusters, and live cloud billing have NOT been compared with budgets or adjustments in this environment. Mixed model, tool, skill, and agent spend is exercised end to end against local mocks and fixed tariffs. The tool-usage integration tests also exercise priced response bytes.

## Replay budget changes on historical usage

`aiplex budgets replay` runs offline against a JSON usage snapshot. It applies each budget specification to the same eligible exchanges, with a separate empty set of QuotaPlex counters for each scenario. Supply an optional baseline to see which exchanges the candidate newly allows or refuses. A refusal does not consume capacity, so accepting one earlier exchange can change the result for a later one even when the total refusal count stays the same.

Export one tenant's raw usage ledger for the comparison period. Start at or before the earliest budget window you want to analyze so the snapshot includes earlier activity. A report counts exclusions but can only account for records present in the file.

```sh
aiplex usage records --since 2026-04-01T00:00:00Z --until 2026-04-08T00:00:00Z \
  --all -o json > ledger.json
aiplex budgets list -o json | jq 'map(.spec)' > baseline.json
aiplex budgets replay --records ledger.json --budgets candidate.json --baseline baseline.json -o json
```

Both budget files are JSON arrays of specifications. Include every parent and any competing tiers in the scenario. An empty array represents a scenario with no budget limits. For example, this candidate caps each principal's requests for each provider and model, per UTC day, through the `ide` access point.

```json
[
  {
    "id": "ide-daily-model-requests",
    "partition": "per_principal_model",
    "members": {"access_points": ["ide"]},
    "limit": {"unit": "requests", "amount": "500"},
    "window": {"kind": "calendar", "unit": "day", "time_zone": "UTC"}
  }
]
```

Replay supports request limits and USD cost limits with `metering_basis: "gross"` and up to six decimal places. It supports shared, per-principal and per-principal-model counters, source-qualified groups and principal or access-point selectors with provider, surface and model filters. The report counts allowed exchanges (including those with no matching budget), refusals by reason and budget, and excluded exchanges by reason. Input with a truncation marker or continuation cursor is refused.

Replay uses completed, successful, single-attempt managed model exchanges with recorded dispatch evidence. Other planes, reported and egress-callout usage, cache hits, batches, sessions, delegated or nested calls, and multiple routing attempts fall outside this sample. When either policy needs group membership or settled gross USD and that evidence is unavailable, the exchange is excluded from both scenarios. Project, client registration and agent selectors, actor and project partitions, token limits, and net cost limits require data or accounting outside this replay.

The ledger's start and finish times approximate admission and settlement. For cost replay, the recorded gross amount stands in for the cost bound that live admission would reserve. The report estimates effects on the observed sample. It does not reconstruct prior balances, open holds, top-ups, per-caller and organization controls, routing changes, or the traffic a different policy would have generated. Settled ledger costs are AIPlex accounting amounts. Replay makes no claim about provider invoices or future savings.
