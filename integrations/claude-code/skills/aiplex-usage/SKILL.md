---
name: aiplex-usage
description: Answer "what did I spend", "what is my cache hit rate", "how much budget is left", "which models did I use" and "why was my request denied" from the caller's own AIPlex usage ledger and budgets, and for administrators "does our cost match the Google Cloud bill". Use when the user asks about AIPlex cost, tokens, prompt caching, budgets, errors, denials or billing reconciliation.
---

# Answer usage, budget and denial questions

Prefer the `aiplex` MCP tools (this plugin starts them with `aiplex mcp serve`). They are read-only, use the user's own token and only return what the caller is authorized to see. If the tools are not available, the CLI gives the same data.

| Question | MCP tool | CLI equivalent |
| --- | --- | --- |
| Who am I to AIPlex? | `whoami` | `aiplex whoami --server` |
| Which access points can I use? | `list_access_points` | `aiplex access-points list` |
| Which models does one offer? | `list_models` | `aiplex connect <access-point>` |
| Totals of requests, tokens, cache hit rate, cost | `usage_summary` | `aiplex usage summary --by model --since 7d` |
| Individual requests | `usage_records` | `aiplex usage records --since 24h` |
| Full detail of one request (budgets, attempts, hooks, policy rule) | `get_usage_record` | `aiplex usage get <record-id>` |
| Which correlation tags are enabled (e.g. `by_dag`, `by_branch`) | `get_usage_config` | `aiplex usage config` |
| Spent, reserved and remaining in a budget | `budget_status` | `aiplex budgets status <budget-id>` |
| List tenant budgets (operators) | `list_budgets` | `aiplex budgets list` |
| Which models have no price, and other setup mistakes (admins) | `setup_checks` | `aiplex doctor --setup` |
| Does AIPlex's cost match the Google Cloud bill (admins) | `billing_reconcile` | `aiplex usage reconcile --bigquery-table <project>.<dataset>.<table>` |

## What did I spend (and cache efficiency)

1. Call `usage_summary` with `group_by` such as `["model"]`, `["budget"]`, `["tag:by_dag"]` or `["tag:by_branch"]` and the window the user asked for (`since` such as `7d`, optional `until`).
2. Report requests, tokens, `cache_hit_ratio` / `uncached_input_tokens` (prompt cache efficiency) and cost per group.
3. Be exact about unknowns. A missing token count, cost, `cache_hit_ratio` or `uncached_input_tokens` is **unknown**, never zero (`0%` or `$0`). If a group says it includes bounded usage (lower bound, ambiguous or partial), say the figure is not final. If a model has no price, its cost is unknown; that is a price-configuration gap, not free usage. Costs in different currencies or bases are not added together.
4. If the summary says it was truncated, say the totals cover only the newest records and narrow the window.

## Why was I denied or why did it fail

1. Call `usage_records` with `status` set to `denied` (policy or quota refused the call) or `error` (the upstream or gateway failed), a recent `since`, and `limit` 10. When the user gives an exact `request_id`, `client_request_id` or `trace_id`, pass it directly without needing a `since` window.
2. Call `get_usage_record` on a matching record ID to inspect `error_class`, `tool_policy_rule`, `budget_ids`, `hooks`, `attempts`, `tags`, access point, model and caller kind. Quote `error_class` and `tool_policy_rule` instead of guessing.
3. For a policy denial, `whoami` shows the roles and scopes the caller actually has. Compare them with what the model or tool needs; a user token can reach an access point yet still lack the grant for a model.
4. For a quota decision, the CLI can show what admission would do: `aiplex quota preview --help` lists its arguments, and `aiplex quota attempt <id>` reads one attempt.
5. A refusal by a budget (an error class such as `budget_exceeded` or `budget_exhausted`) is answered by `budget_status` (or `aiplex budgets status <budget-id>`): it shows spent, reserved and remaining for the current window. Members see their own budgets; operators can also call `list_budgets` (`aiplex budgets list`) and `aiplex list denials`.

## Does our cost match the Google Cloud bill (administrators)

1. Call `billing_config` to check that the server is configured to read billing; if it is not, it names the missing settings, which an operator sets in the server configuration. Without server configuration, the CLI `aiplex usage reconcile --bigquery-table <project>.<dataset>.<table>` runs the same comparison with the user's own Google credentials.
2. Call `billing_reconcile` (default window 72h, tolerance 2%, `compare` gross or net). Report `summary.ok`, the rows that are `outside_tolerance`, `unverified` or `currency_mismatch`, and their notes.
3. An `unverified` row means AIPlex has records of unknown cost there: say the AIPlex amount is a lower bound, never that the cost is zero. `setup_checks` lists the models without a price; `price_sync_plan` shows what a price sync from the billing account would write. Neither tool writes: an administrator applies a sync in the Console or with `aiplex usage prices sync --billing-account <id> --mapping prices-mapping.yaml --apply`, only after reviewing the plan.
4. Days from `incomplete_from` on are incomplete (the export lags 24 to 48 hours); do not report them as a mismatch.

## Feedback

Feedback on a record is a write. Run `aiplex usage feedback <record-id> --score <-1..1>` only when the user asks to rate a specific request, and show the record ID first. It is append-only: a later entry replaces the current one, and the history stays.

If nothing matches, widen `since`, check the `access_point` or `tags` filter (use `get_usage_config` to see allowed tag keys), and confirm with `whoami` that the token is the identity the user expects. A different token means a different caller and different usage.

Never print or ask for the access token. The tools never need it from you.
